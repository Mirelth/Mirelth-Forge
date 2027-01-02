package tools

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// P1-7 Tool Image Sidecar bridge.
//
// computer_screenshot, browser_screenshot and image read_file all funnel their
// pixels through this bridge: it scales oversized captures to a vision-friendly
// long edge, stores a content-addressed handle, and returns the signed sidecar
// marker that protocol serializers translate into native image blocks.

const (
	toolImageMaxEdgeDefault  = 1568
	toolImageInputMaxBytes   = 20 << 20
	toolImageDefaultQuestion = "详细描述这张图片中的界面结构、文字内容、报错信息以及与软件工程/布局相关的关键技术细节。"
)

func toolImageMaxEdge() int {
	raw := strings.TrimSpace(os.Getenv("FORGE_TOOL_IMAGE_MAX_EDGE"))
	if raw == "" {
		return toolImageMaxEdgeDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 64 {
		return toolImageMaxEdgeDefault
	}
	if n > 4096 {
		n = 4096
	}
	return n
}

// toolVisionMain reports whether the main model can receive native images.
func toolVisionMain(guard *Guard) bool {
	if guard == nil || guard.Cfg == nil {
		return false
	}
	return config.MainModelSupportsVision(*guard.Cfg)
}

func toolImageExt(path string) (string, bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	}
	return "", false
}

func detectToolImageMIME(data []byte, path string) string {
	if ct := http.DetectContentType(data); strings.HasPrefix(ct, "image/") {
		return ct
	}
	if mime, ok := toolImageExt(path); ok {
		return mime
	}
	switch media.ExtensionForImage(data) {
	case ".png":
		return "image/png"
	case ".jpg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return "image/png"
}

func fitWithin(w, h, maxEdge int) (int, int) {
	if maxEdge <= 0 || (w <= maxEdge && h <= maxEdge) {
		return w, h
	}
	if w >= h {
		nh := h * maxEdge / w
		if nh < 1 {
			nh = 1
		}
		return maxEdge, nh
	}
	nw := w * maxEdge / h
	if nw < 1 {
		nw = 1
	}
	return nw, maxEdge
}

func resizeBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return dst
	}
	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*float64(sh)/float64(dstH) - 0.5
		y0 := int(sy)
		fy := sy - float64(y0)
		if y0 < 0 {
			y0, fy = 0, 0
		}
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		if y0 >= sh {
			y0 = sh - 1
		}
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*float64(sw)/float64(dstW) - 0.5
			x0 := int(sx)
			fx := sx - float64(x0)
			if x0 < 0 {
				x0, fx = 0, 0
			}
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			if x0 >= sw {
				x0 = sw - 1
			}
			c00 := color.RGBAModel.Convert(src.At(b.Min.X+x0, b.Min.Y+y0)).(color.RGBA)
			c10 := color.RGBAModel.Convert(src.At(b.Min.X+x1, b.Min.Y+y0)).(color.RGBA)
			c01 := color.RGBAModel.Convert(src.At(b.Min.X+x0, b.Min.Y+y1)).(color.RGBA)
			c11 := color.RGBAModel.Convert(src.At(b.Min.X+x1, b.Min.Y+y1)).(color.RGBA)
			blend := func(p00, p10, p01, p11 uint8) uint8 {
				top := float64(p00)*(1-fx) + float64(p10)*fx
				bottom := float64(p01)*(1-fx) + float64(p11)*fx
				v := top*(1-fy) + bottom*fy
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v + 0.5)
			}
			dst.SetRGBA(x, y, color.RGBA{
				R: blend(c00.R, c10.R, c01.R, c11.R),
				G: blend(c00.G, c10.G, c01.G, c11.G),
				B: blend(c00.B, c10.B, c01.B, c11.B),
				A: blend(c00.A, c10.A, c01.A, c11.A),
			})
		}
	}
	return dst
}

// prepareToolImageData scales an image when its long edge exceeds the vision
// limit and reports the dimensions/mime of the bytes that will be sent.
func prepareToolImageData(data []byte, path string) (out []byte, mime string, w, h int, err error) {
	if len(data) == 0 {
		return nil, "", 0, 0, fmt.Errorf("图片数据为空")
	}
	if len(data) > toolImageInputMaxBytes {
		return nil, "", 0, 0, fmt.Errorf("图片超过 %d bytes 上限", toolImageInputMaxBytes)
	}
	mime = detectToolImageMIME(data, path)
	maxEdge := toolImageMaxEdge()
	if img, _, decErr := image.Decode(bytes.NewReader(data)); decErr == nil {
		bounds := img.Bounds()
		w, h = bounds.Dx(), bounds.Dy()
		tw, th := fitWithin(w, h, maxEdge)
		if tw > 0 && th > 0 && (tw != w || th != h) {
			resized := resizeBilinear(img, tw, th)
			var buf bytes.Buffer
			if encErr := png.Encode(&buf, resized); encErr == nil {
				return buf.Bytes(), "image/png", tw, th, nil
			}
		}
	} else if cfg, _, cfgErr := image.DecodeConfig(bytes.NewReader(data)); cfgErr == nil {
		w, h = cfg.Width, cfg.Height
	}
	return data, mime, w, h, nil
}

// buildToolImageAttachment scales and stores the image handle and signs its
// sidecar marker.
func buildToolImageAttachment(guard *Guard, source, originalPath string, data []byte) (config.ToolImageRef, string, error) {
	scaled, mime, w, h, err := prepareToolImageData(data, originalPath)
	if err != nil {
		return config.ToolImageRef{}, "", err
	}
	if len(scaled) > config.ToolImageMaxBytes() {
		return config.ToolImageRef{}, "", fmt.Errorf("图片缩放后仍为 %d bytes，超过 %d bytes 上限", len(scaled), config.ToolImageMaxBytes())
	}
	dataDir := ""
	if guard != nil && guard.Cfg != nil {
		dataDir = strings.TrimSpace(guard.Cfg.DataDir)
	}
	if dataDir == "" {
		return config.ToolImageRef{}, "", fmt.Errorf("未设置 DataDir，无法保存图像句柄")
	}
	handle, sum, err := media.StoreImage(dataDir, scaled)
	if err != nil {
		return config.ToolImageRef{}, "", err
	}
	ref := config.ToolImageRef{
		Path:         handle,
		OriginalPath: originalPath,
		MIME:         mime,
		Width:        w,
		Height:       h,
		Source:       source,
		Status:       "ready",
		Bytes:        len(scaled),
		SHA256:       sum,
	}
	marker := config.FormatToolImageMarker(ref)
	if marker == "" {
		return config.ToolImageRef{}, "", fmt.Errorf("无法序列化图像标记")
	}
	return ref, marker, nil
}

func attachToolImageFile(guard *Guard, source, path string) (config.ToolImageRef, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return config.ToolImageRef{}, "", err
	}
	if info.IsDir() {
		return config.ToolImageRef{}, "", fmt.Errorf("图片路径是目录")
	}
	if info.Size() > toolImageInputMaxBytes {
		return config.ToolImageRef{}, "", fmt.Errorf("图片超过 %d bytes 上限", toolImageInputMaxBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return config.ToolImageRef{}, "", err
	}
	return buildToolImageAttachment(guard, source, path, data)
}

func isImageFilePath(path string) bool {
	_, ok := toolImageExt(path)
	return ok
}

func isImageBytes(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	return strings.HasPrefix(http.DetectContentType(data), "image/") || media.ExtensionForImage(data) != ".bin"
}

func imageDisplaySize(data []byte) (int, int) {
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		return cfg.Width, cfg.Height
	}
	return 0, 0
}

// readFileImageResult handles read_file on an image file: vision main models
// get the image directly, non-vision models fall back to AnalyzeImage.
func readFileImageResult(ctx context.Context, guard *Guard, abs, disp string, args map[string]any) (*synth.ToolResult, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return synth.NewToolErrorResult(err.Error()), nil
	}
	if info.Size() > toolImageInputMaxBytes {
		return synth.NewToolErrorResult(fmt.Sprintf("图片超过 %d bytes 上限：%s", toolImageInputMaxBytes, disp)), nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return synth.NewToolErrorResult(err.Error()), nil
	}
	if len(data) == 0 {
		return synth.NewToolErrorResult("图片文件为空：" + disp), nil
	}
	if guard != nil && guard.Files != nil {
		guard.Files.MarkRead(abs, data)
	}
	ow, oh := imageDisplaySize(data)
	mime := detectToolImageMIME(data, abs)
	header := fmt.Sprintf("[image] %s (%d bytes, %s)", disp, len(data), mime)
	if ow > 0 && oh > 0 {
		header += fmt.Sprintf(" | %dx%d px", ow, oh)
	}
	question, _ := strArg(args, "question")
	question = strings.TrimSpace(question)
	if question == "" {
		question = toolImageDefaultQuestion
	}
	if toolVisionMain(guard) {
		ref, marker, aerr := buildToolImageAttachment(guard, "read_file", abs, data)
		if aerr == nil {
			sb := header
			if ref.Width != ow || ref.Height != oh {
				sb += fmt.Sprintf("\n[已缩放至 %dx%d px（视觉模型直接接收）]", ref.Width, ref.Height)
			}
			sb += "\n" + marker
			return synth.NewToolResult(sb), nil
		}
		header += "\n[图像附件生成失败] " + aerr.Error()
		if guard == nil || guard.AnalyzeImage == nil {
			return synth.NewToolResult(header), nil
		}
	}
	if guard != nil && guard.AnalyzeImage != nil {
		analysis, aerr := guard.AnalyzeImage(ctx, abs, question)
		if aerr != nil {
			return synth.NewToolResult(header + "\n\n[视觉分析失败] " + aerr.Error()), nil
		}
		return synth.NewToolResult(header + "\n\n[视觉分析]\n" + security.WrapUntrustedData("read_file", analysis)), nil
	}
	return synth.NewToolResult(header + "\n当前主模型不支持视觉输入，且未配置多模态分析模型；无法直接发送图片内容。"), nil
}
