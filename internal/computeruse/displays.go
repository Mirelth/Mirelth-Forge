package computeruse

import (
	"encoding/json"
	"fmt"
	"math"
)

type darwinScreenJSON struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	W       float64 `json:"w"`
	H       float64 `json:"h"`
	Scale   float64 `json:"scale"`
	Primary bool    `json:"primary"`
}

// parseDarwinDisplaysJSON converts the NSScreen.screens JSON emitted by the
// macOS JXA probe into scaled Display records. Kept platform-independent so the
// multi-monitor mapping is unit tested on every CI host.
func parseDarwinDisplaysJSON(raw []byte, scale float64) ([]Display, error) {
	if scale <= 0 {
		scale = 1
	}
	var screens []darwinScreenJSON
	if err := json.Unmarshal(raw, &screens); err != nil {
		return nil, fmt.Errorf("解析 NSScreen 显示器列表失败：%w", err)
	}
	if len(screens) == 0 {
		return nil, fmt.Errorf("未发现任何显示器")
	}
	out := make([]Display, 0, len(screens))
	for i, s := range screens {
		if s.W <= 0 || s.H <= 0 {
			continue
		}
		name := fmt.Sprintf("display-%d", i)
		primary := s.Primary
		if i == 0 && !primary {
			primary = true
		}
		if primary && name == fmt.Sprintf("display-%d", i) {
			name = "primary"
		}
		screenScale := s.Scale
		if screenScale <= 0 {
			screenScale = scale
		}
		out = append(out, Display{
			Index:   i,
			Name:    name,
			Primary: primary,
			X:       int(math.Round(s.X * screenScale)),
			Y:       int(math.Round(s.Y * screenScale)),
			Width:   int(math.Round(s.W * screenScale)),
			Height:  int(math.Round(s.H * screenScale)),
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("NSScreen 未返回有效显示器尺寸")
	}
	return out, nil
}
