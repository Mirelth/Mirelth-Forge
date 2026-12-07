package tools

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type gitIgnoreRule struct {
	baseRel  string
	negated  bool
	dirOnly  bool
	anchored bool
	hasSlash bool
	re       *regexp.Regexp
}

type gitIgnoreMatcher struct {
	root   string
	rules  []gitIgnoreRule
	loaded map[string]bool
}

func newGitIgnoreMatcher(root string) *gitIgnoreMatcher {
	m := &gitIgnoreMatcher{
		root:   root,
		loaded: map[string]bool{},
	}
	m.loadFile(filepath.Join(root, ".git", "info", "exclude"), "")
	m.LoadDir(root)
	return m
}

func (m *gitIgnoreMatcher) LoadDir(dir string) {
	if m == nil {
		return
	}
	clean := filepath.Clean(dir)
	if m.loaded[clean] {
		return
	}
	m.loaded[clean] = true
	rel, err := filepath.Rel(m.root, clean)
	if err != nil || rel == "." {
		rel = ""
	} else {
		rel = filepath.ToSlash(rel)
	}
	m.loadFile(filepath.Join(clean, ".gitignore"), rel)
	m.loadFile(filepath.Join(clean, ".ignore"), rel)
}

func (m *gitIgnoreMatcher) loadFile(path, baseRel string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		r, ok := compileGitIgnoreLine(line, baseRel)
		if ok {
			m.rules = append(m.rules, r)
		}
	}
}

func compileGitIgnoreLine(raw, baseRel string) (gitIgnoreRule, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "#") {
		return gitIgnoreRule{}, false
	}
	neg := false
	if strings.HasPrefix(s, "!") {
		neg = true
		s = s[1:]
	} else if strings.HasPrefix(s, `\#`) || strings.HasPrefix(s, `\!`) {
		s = s[1:]
	}
	dirOnly := false
	if strings.HasSuffix(s, "/") {
		dirOnly = true
		s = strings.TrimRight(s, "/")
	}
	if s == "" {
		return gitIgnoreRule{}, false
	}
	anchored := false
	if strings.HasPrefix(s, "/") {
		anchored = true
		s = strings.TrimLeft(s, "/")
	}
	hasSlash := strings.Contains(s, "/")
	re, err := globToRe(s)
	if err != nil {
		return gitIgnoreRule{}, false
	}
	return gitIgnoreRule{
		baseRel:  baseRel,
		negated:  neg,
		dirOnly:  dirOnly,
		anchored: anchored,
		hasSlash: hasSlash,
		re:       re,
	}, true
}

// Match reports whether slash-separated rel path (relative to m.root) should be ignored.
func (m *gitIgnoreMatcher) Match(rel string, isDir bool) bool {
	if m == nil || len(m.rules) == 0 {
		return false
	}
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	ignored := false
	for _, r := range m.rules {
		sub := rel
		if r.baseRel != "" {
			prefix := r.baseRel + "/"
			if !strings.HasPrefix(rel, prefix) {
				continue
			}
			sub = strings.TrimPrefix(rel, prefix)
		}
		if r.dirOnly && !isDir {
			if !r.matchesAncestorDir(sub) {
				continue
			}
			ignored = !r.negated
			continue
		}
		if r.matchesPath(sub) {
			ignored = !r.negated
		}
	}
	return ignored
}

func (r gitIgnoreRule) matchesAncestorDir(sub string) bool {
	parts := strings.Split(sub, "/")
	for i := 0; i < len(parts)-1; i++ {
		prefix := strings.Join(parts[:i+1], "/")
		if r.matchesPath(prefix) {
			return true
		}
	}
	return false
}

func (r gitIgnoreRule) matchesPath(sub string) bool {
	if r.anchored || r.hasSlash {
		return r.re.MatchString(sub)
	}
	base := sub
	if idx := strings.LastIndexByte(sub, '/'); idx >= 0 {
		base = sub[idx+1:]
	}
	return r.re.MatchString(base) || r.re.MatchString(sub)
}
