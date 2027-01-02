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

func hasNTFSADS(target string) bool {
	rest := target
	if len(rest) >= 2 && ((rest[0] >= 'A' && rest[0] <= 'Z') || (rest[0] >= 'a' && rest[0] <= 'z')) && rest[1] == ':' {
		rest = rest[2:]
	}
	return strings.ContainsRune(rest, ':')
}

// resolveLinks resolves both POSIX symlinks and Windows directory junctions
// across every path component (Go's filepath.EvalSymlinks does not reliably
// resolve Windows junctions, so os.Readlink is used explicitly).
func resolveLinks(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	resolved, err := resolveLinkChain(abs, 0)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(resolved); err == nil {
		return real, nil
	}
	return resolved, nil
}

func resolveLinkChain(p string, depth int) (string, error) {
	if depth > 32 {
		return "", fmt.Errorf("符号链接/junction 层级过深：%s", p)
	}
	if target, err := os.Readlink(p); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(p), target)
		}
		return resolveLinkChain(filepath.Clean(target), depth+1)
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	resolvedParent, err := resolveLinkChain(parent, depth)
	if err != nil {
		return "", err
	}
	if resolvedParent == parent {
		return p, nil
	}
	return filepath.Join(resolvedParent, filepath.Base(p)), nil
}

// ResolveWithin restricts target inside cwd, rejecting ../, absolute escapes,
// NTFS ADS streams, and symlinks/junctions pointing outside cwd.
func ResolveWithin(cwd, target string) (string, error) {
	if strings.TrimSpace(target) == "" {
		return "", fmt.Errorf("路径不能为空")
	}
	if hasNTFSADS(target) {
		return "", fmt.Errorf("路径包含非法冒号或 NTFS ADS 备用数据流，已拒绝：%s", target)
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

	realCwd, err := resolveLinks(cwd)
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

	if _, lerr := os.Lstat(abs); lerr == nil {
		realTarget, err := resolveLinks(abs)
		if err != nil {
			return "", fmt.Errorf("无法解析目标路径真实位置，已拒绝：%w", err)
		}
		return anchor(realTarget)
	}

	// File doesn't exist yet: walk up to nearest existing ancestor and validate.
	ancestor := filepath.Dir(abs)
	rest := []string{filepath.Base(abs)}
	for {
		if _, lerr := os.Lstat(ancestor); lerr == nil {
			realAnc, err := resolveLinks(ancestor)
			if err != nil {
				return "", fmt.Errorf("无法解析祖先目录真实路径，已拒绝：%w", err)
			}
			joined := filepath.Join(append([]string{realAnc}, rest...)...)
			return anchor(joined)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return "", fmt.Errorf("无法定位目标路径的有效祖先目录，已拒绝：%s", target)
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
