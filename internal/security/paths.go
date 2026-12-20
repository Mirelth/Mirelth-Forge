package security

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func withinReal(realCwd, realTarget string) bool {
	rel, err := filepath.Rel(realCwd, realTarget)
	if err != nil {
		return false
	}
	if rel == "." || rel == "" {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// ResolveWithin restricts target inside cwd, rejecting ../, absolute escapes, and symlinks/junctions pointing outside cwd.
func ResolveWithin(cwd, target string) (string, error) {
	if strings.TrimSpace(target) == "" {
		return "", fmt.Errorf("路径不能为空")
	}
	isAbs := filepath.IsAbs(target)
	var abs string
	if isAbs {
		abs = filepath.Clean(target)
	} else {
		abs = filepath.Clean(filepath.Join(cwd, target))
	}
	rel, err := filepath.Rel(cwd, abs)
	lexicallyOutside := err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel)
	if !isAbs && lexicallyOutside {
		return "", fmt.Errorf("路径超出工作目录，已拒绝：%s", target)
	}

	realCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", fmt.Errorf("无法解析工作目录真实路径，已拒绝：%w", err)
	}

	anchor := func(realTarget string) (string, error) {
		if !withinReal(realCwd, realTarget) {
			if lexicallyOutside {
				return "", fmt.Errorf("路径超出工作目录，已拒绝：%s", target)
			}
			return "", fmt.Errorf("路径经由符号链接指向工作目录之外，已拒绝：%s", target)
		}
		if lexicallyOutside {
			relFromReal, rerr := filepath.Rel(realCwd, realTarget)
			if rerr != nil {
				return "", fmt.Errorf("路径超出工作目录，已拒绝：%s", target)
			}
			return filepath.Clean(filepath.Join(cwd, relFromReal)), nil
		}
		return abs, nil
	}

	if realTarget, err := filepath.EvalSymlinks(abs); err == nil {
		return anchor(realTarget)
	}

	// File doesn't exist yet: walk up to nearest existing ancestor and validate.
	ancestor := filepath.Dir(abs)
	rest := []string{filepath.Base(abs)}
	for {
		if realAnc, err := filepath.EvalSymlinks(ancestor); err == nil {
			joined := filepath.Join(append([]string{realAnc}, rest...)...)
			return anchor(joined)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			if lexicallyOutside {
				return "", fmt.Errorf("路径超出工作目录，已拒绝：%s", target)
			}
			return abs, nil
		}
		rest = append([]string{filepath.Base(ancestor)}, rest...)
		ancestor = parent
	}
}

func RelativeDisplay(cwd, abs string) string {
	rel, err := filepath.Rel(cwd, abs)
	if err != nil || rel == "" {
		return "."
	}
	return filepath.ToSlash(rel)
}

func IsBinary(data []byte) bool {
	n := len(data)
	if n > 8192 {
		n = 8192
	}
	for i := 0; i < n; i++ {
		if data[i] == 0 {
			return true
		}
	}
	return false
}

func LstatExists(p string) (os.FileInfo, bool) {
	info, err := os.Lstat(p)
	if err != nil {
		return nil, false
	}
	return info, true
}
