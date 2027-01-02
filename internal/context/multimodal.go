package context

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const MaxImageBytes = 10 * 1024 * 1024

var imageExts = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

func IsImageExt(p string) bool {
	_, ok := imageExts[strings.ToLower(filepath.Ext(p))]
	return ok
}

func LoadImagePart(cwd, imgPath string, allowOutside bool) (synth.ContentPart, string, error) {
	ext := strings.ToLower(filepath.Ext(imgPath))
	mime, ok := imageExts[ext]
	if !ok {
		return synth.ContentPart{}, "", fmt.Errorf("不支持的图片格式：%s（支持 png/jpg/webp/gif）", ext)
	}
	var abs string
	var err error
	if allowOutside && filepath.IsAbs(imgPath) {
		abs = filepath.Clean(imgPath)
	} else {
		abs, err = security.ResolveWithin(cwd, imgPath)
		if err != nil {
			return synth.ContentPart{}, "", err
		}
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return synth.ContentPart{}, "", fmt.Errorf("读取图片失败：%w", err)
	}
	if len(data) == 0 {
		return synth.ContentPart{}, "", fmt.Errorf("图片文件为空：%s", imgPath)
	}
	if len(data) > MaxImageBytes {
		return synth.ContentPart{}, "", fmt.Errorf("图片超过 10MB 上限：%s", imgPath)
	}
	b64 := base64.StdEncoding.EncodeToString(data)
	return synth.ContentPart{
		Type:   string(synth.ContentTypeImageB64),
		Data:   b64,
		MIME:   mime,
		Detail: "auto",
	}, abs, nil
}

// BuildUserMessage expands @file / @dir references and attaches any explicit or @-referenced images.
func BuildUserMessage(cwd, text string, explicitImages []string) (synth.Message, []ResolvedRef, []string, error) {
	expanded, refs, warnings := Expand(cwd, text, 64*1024)
	var parts []synth.ContentPart
	seenImg := map[string]bool{}

	for _, ref := range refs {
		if ref.Kind != "image" {
			continue
		}
		part, abs, err := LoadImagePart(cwd, ref.Path, false)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		if !seenImg[abs] {
			seenImg[abs] = true
			parts = append(parts, part)
		}
	}
	for _, img := range explicitImages {
		part, abs, err := LoadImagePart(cwd, img, true)
		if err != nil {
			return synth.Message{}, refs, warnings, err
		}
		if !seenImg[abs] {
			seenImg[abs] = true
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return synth.UserMessage(expanded), refs, warnings, nil
	}
	allParts := append([]synth.ContentPart{{Type: string(synth.ContentTypeText), Text: expanded}}, parts...)
	msg := synth.Message{
		Role:    synth.RoleUser,
		Content: expanded,
	}
	synth.SetMessageContentParts(&msg, allParts)
	return msg, refs, warnings, nil
}
