package snapshot

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

const (
	maxCopyFileBytes = 2 * 1024 * 1024
	maxCopyFiles     = 5000
	manifestMaxFiles = 200_000
	manifestMaxDepth = 64
	manifestFileName = ".forge-manifest.json"
)

var ignoredDirs = map[string]bool{
	"node_modules": true, ".git": true, ".forge": true, ".svn": true, ".hg": true,
	"vendor": true, "__pycache__": true, ".venv": true, "dist": true, "build": true,
	"target": true, ".next": true, ".cache": true,
}

var writeTools = map[string]bool{
	"write_file": true, "edit_file": true, "multi_edit": true, "apply_patch": true,
	"lsp_rename": true, "lsp_code_action": true,
}

type Snapshot struct {
	ID        int    `json:"id"`
	CreatedAt int64  `json:"createdAt"`
	Label     string `json:"label"`
	Kind      string `json:"kind"` // "git" | "copy"
}

type manifestData struct {
	Files    []string `json:"files"`
	Skipped  []string `json:"skipped"`
	Complete bool     `json:"complete"`
}

func ShouldSnapshot(toolName string, args map[string]any) bool {
	if writeTools[toolName] {
		return true
	}
	if toolName == "bash" {
		cmd, _ := args["command"].(string)
		return security.BashNeedsSnapshot(cmd)
	}
	return false
}

func deletable(rel string) bool {
	first := strings.Split(filepath.ToSlash(rel), "/")[0]
	return !ignoredDirs[first]
}

func gitEnv(extra map[string]string) []string {
	env := append([]string{}, os.Environ()...)
	env = append(env,
		"GIT_AUTHOR_NAME=forge",
		"GIT_AUTHOR_EMAIL=forge@localhost",
		"GIT_COMMITTER_NAME=forge",
		"GIT_COMMITTER_EMAIL=forge@localhost",
		"GIT_CONFIG_COUNT=3",
		"GIT_CONFIG_KEY_0=core.autocrlf",
		"GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=core.safecrlf",
		"GIT_CONFIG_VALUE_1=false",
		"GIT_CONFIG_KEY_2=core.filemode",
		"GIT_CONFIG_VALUE_2=false",
	)
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

func runGit(cwd string, extra map[string]string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = cwd
	cmd.Env = gitEnv(extra)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

func detectGitDir(cwd string) string {
	out, err := runGit(cwd, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

type walkResult struct {
	files    []string
	complete bool
}

func walkFiles(root string, maxFiles, maxDepth int) walkResult {
	var out []string
	complete := true
	var visit func(dir string, depth int)
	visit = func(dir string, depth int) {
		if depth > maxDepth || len(out) >= maxFiles {
			complete = false
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			complete = false
			return
		}
		for _, entry := range entries {
			if ignoredDirs[entry.Name()] {
				continue
			}
			abs := filepath.Join(dir, entry.Name())
			info, err := os.Lstat(abs)
			if err != nil {
				complete = false
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				continue
			}
			if info.IsDir() {
				visit(abs, depth+1)
			} else if info.Mode().IsRegular() {
				out = append(out, abs)
			}
			if len(out) >= maxFiles {
				complete = false
				return
			}
		}
	}
	visit(root, 0)
	return walkResult{files: out, complete: complete}
}

type Store struct {
	mu         sync.Mutex
	cwd        string
	dataDir    string
	sessionID  string
	gitDir     string
	nextID     int
	count      int
	countKnown bool
	last       *Snapshot
}

func NewStore(cwd, dataDir, sessionID string) *Store {
	s := &Store{
		cwd:       cwd,
		dataDir:   dataDir,
		sessionID: sessionID,
		gitDir:    detectGitDir(cwd),
	}
	maxID, count := s.scanExistingIDs()
	s.nextID = maxID + 1
	s.count = count
	s.countKnown = true
	return s
}

func (s *Store) IsGit() bool { return s.gitDir != "" }

func (s *Store) copyRoot() string {
	return filepath.Join(s.dataDir, "checkpoints", s.sessionID)
}

func sanitizeSessionKey(id string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(id) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

func (s *Store) sessionKey() string {
	return sanitizeSessionKey(s.sessionID)
}

func (s *Store) gitRefPrefix() string {
	return "refs/forge/checkpoints/" + s.sessionKey()
}

func (s *Store) gitIndexPath(forgeDir string, id int) string {
	return filepath.Join(forgeDir, fmt.Sprintf("ck-%s-%d.index", s.sessionKey(), id))
}

func writeFileAtomicMode(dest string, data []byte, perm os.FileMode) error {
	if perm == 0 {
		perm = 0o644
	}
	if info, err := os.Lstat(dest); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝写入符号链接：%s", dest)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("目标不是常规文件：%s", dest)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".forge-snap-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Store) scanExistingIDs() (int, int) {
	maxID := 0
	count := 0
	if s.gitDir != "" {
		if out, err := runGit(s.cwd, nil, "for-each-ref", "--format=%(refname)", s.gitRefPrefix()); err == nil {
			for _, line := range strings.Split(out, "\n") {
				parts := strings.Split(strings.TrimSpace(line), "/")
				if len(parts) == 0 {
					continue
				}
				if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil && n > 0 {
					count++
					if n > maxID {
						maxID = n
					}
				}
			}
		}
		return maxID, count
	}
	if entries, err := os.ReadDir(s.copyRoot()); err == nil {
		for _, e := range entries {
			if n, err := strconv.Atoi(e.Name()); err == nil && n > 0 {
				count++
				if n > maxID {
					maxID = n
				}
			}
		}
	}
	return maxID, count
}

func (s *Store) Create(label string) (*Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UnixMilli()
	if s.gitDir != "" {
		snap, err := s.createGit(label, now)
		if err != nil {
			return nil, err
		}
		s.last = snap
		s.count++
		s.countKnown = true
		return snap, nil
	}
	snap, err := s.createCopy(label, now)
	if err != nil {
		return nil, err
	}
	s.last = snap
	s.count++
	s.countKnown = true
	return snap, nil
}

// Count returns the number of stored snapshots in O(1) time without spawning git.
func (s *Store) Count() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	if s.countKnown {
		c := s.count
		s.mu.Unlock()
		return c
	}
	s.mu.Unlock()
	return len(s.List())
}

func (s *Store) createGit(label string, now int64) (*Snapshot, error) {
	forgeDir := filepath.Join(s.gitDir, "forge")
	if err := os.MkdirAll(forgeDir, 0o755); err != nil {
		return nil, err
	}
	id := s.nextID
	s.nextID++
	tmpIndex := filepath.Join(forgeDir, fmt.Sprintf("tmp-index-%s-%d", s.sessionKey(), id))
	defer os.Remove(tmpIndex)

	env := map[string]string{"GIT_INDEX_FILE": tmpIndex}
	hasHead := false
	if _, err := runGit(s.cwd, nil, "rev-parse", "--verify", "HEAD"); err == nil {
		hasHead = true
	}
	if hasHead {
		if _, err := runGit(s.cwd, env, "read-tree", "HEAD"); err != nil {
			s.nextID = id
			return nil, err
		}
	} else {
		if _, err := runGit(s.cwd, env, "read-tree", "--empty"); err != nil {
			s.nextID = id
			return nil, err
		}
	}
	if _, err := runGit(s.cwd, env, "add", "-A"); err != nil {
		s.nextID = id
		return nil, err
	}
	tree, err := runGit(s.cwd, env, "write-tree")
	if err != nil {
		s.nextID = id
		return nil, err
	}
	tree = strings.TrimSpace(tree)
	commitArgs := []string{"commit-tree", tree, "-m", fmt.Sprintf("forge checkpoint %d · %s", id, label)}
	if hasHead {
		commitArgs = append(commitArgs, "-p", "HEAD")
	}
	commit, err := runGit(s.cwd, env, commitArgs...)
	if err != nil {
		s.nextID = id
		return nil, err
	}
	commit = strings.TrimSpace(commit)
	if _, err := runGit(s.cwd, nil, "update-ref", fmt.Sprintf("%s/%d", s.gitRefPrefix(), id), commit); err != nil {
		s.nextID = id
		return nil, err
	}
	realIndex := filepath.Join(s.gitDir, "index")
	if data, err := os.ReadFile(realIndex); err == nil {
		_ = writeFileAtomicMode(s.gitIndexPath(forgeDir, id), data, 0o600)
	}
	s.createIgnoredSidecar(id)
	return &Snapshot{ID: id, CreatedAt: now, Label: label, Kind: "git"}, nil
}

func (s *Store) listIgnored() ([]string, bool) {
	raw, err := runGit(s.cwd, nil, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, false
	}
	var out []string
	complete := true
	for _, entry := range strings.Split(raw, "\x00") {
		if entry == "" {
			continue
		}
		if len(out) >= manifestMaxFiles {
			complete = false
			break
		}
		if strings.HasSuffix(entry, "/") {
			rel := strings.TrimSuffix(entry, "/")
			if !deletable(rel) {
				continue
			}
			dirAbs := filepath.Join(s.cwd, filepath.FromSlash(rel))
			info, err := os.Lstat(dirAbs)
			if err != nil {
				complete = false
				continue
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				out = append(out, rel)
				continue
			}
			w := walkFiles(dirAbs, manifestMaxFiles-len(out), manifestMaxDepth)
			if !w.complete {
				complete = false
			}
			for _, abs := range w.files {
				r, _ := filepath.Rel(s.cwd, abs)
				out = append(out, filepath.ToSlash(r))
			}
		} else {
			out = append(out, entry)
		}
	}
	return out, complete
}

func (s *Store) createIgnoredSidecar(id int) {
	target := filepath.Join(s.copyRoot(), strconv.Itoa(id))
	_ = os.MkdirAll(target, 0o700)
	files, complete := s.listIgnored()
	manifest := make([]string, 0, len(files))
	var skipped []string
	copied := 0
	for _, rel := range files {
		manifest = append(manifest, rel)
		if copied >= maxCopyFiles || !deletable(rel) || rel == manifestFileName {
			skipped = append(skipped, rel)
			continue
		}
		safe, err := security.ResolveWithin(s.cwd, rel)
		if err != nil {
			skipped = append(skipped, rel)
			continue
		}
		info, err := os.Lstat(safe)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxCopyFileBytes {
			skipped = append(skipped, rel)
			continue
		}
		data, err := os.ReadFile(safe)
		if err != nil {
			skipped = append(skipped, rel)
			continue
		}
		dest := filepath.Join(target, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(dest), 0o700)
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o600
		}
		if err := os.WriteFile(dest, data, perm); err == nil {
			copied++
		} else {
			skipped = append(skipped, rel)
		}
	}
	raw, _ := json.Marshal(manifestData{Files: manifest, Skipped: skipped, Complete: complete})
	_ = os.WriteFile(filepath.Join(target, manifestFileName), raw, 0o600)
}

func (s *Store) createCopy(label string, now int64) (*Snapshot, error) {
	id := s.nextID
	s.nextID++
	target := filepath.Join(s.copyRoot(), strconv.Itoa(id))
	if err := os.MkdirAll(target, 0o700); err != nil {
		s.nextID = id
		return nil, err
	}
	w := walkFiles(s.cwd, manifestMaxFiles, manifestMaxDepth)
	manifest := make([]string, 0, len(w.files))
	var skipped []string
	copied := 0
	for _, abs := range w.files {
		r, _ := filepath.Rel(s.cwd, abs)
		rel := filepath.ToSlash(r)
		manifest = append(manifest, rel)
		if copied >= maxCopyFiles {
			skipped = append(skipped, rel)
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || info.Size() > maxCopyFileBytes {
			skipped = append(skipped, rel)
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			skipped = append(skipped, rel)
			continue
		}
		dest := filepath.Join(target, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(dest), 0o700)
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o600
		}
		if err := os.WriteFile(dest, data, perm); err != nil {
			skipped = append(skipped, rel)
			continue
		}
		copied++
	}
	raw, _ := json.Marshal(manifestData{Files: manifest, Skipped: skipped, Complete: w.complete})
	_ = os.WriteFile(filepath.Join(target, manifestFileName), raw, 0o600)
	return &Snapshot{ID: id, CreatedAt: now, Label: label, Kind: "copy"}, nil
}

func (s *Store) List() []Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gitDir != "" {
		out, err := runGit(s.cwd, nil, "for-each-ref", "--sort=refname", "--format=%(refname)\t%(creatordate:unix)\t%(subject)", s.gitRefPrefix())
		if err != nil {
			return nil
		}
		var list []Snapshot
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			parts := strings.Split(line, "\t")
			if len(parts) < 3 {
				continue
			}
			refParts := strings.Split(parts[0], "/")
			id, err := strconv.Atoi(refParts[len(refParts)-1])
			if err != nil {
				continue
			}
			sec, _ := strconv.ParseInt(parts[1], 10, 64)
			prefix := fmt.Sprintf("forge checkpoint %d · ", id)
			list = append(list, Snapshot{
				ID:        id,
				CreatedAt: sec * 1000,
				Label:     strings.TrimPrefix(parts[2], prefix),
				Kind:      "git",
			})
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		s.count = len(list)
		s.countKnown = true
		return list
	}

	entries, err := os.ReadDir(s.copyRoot())
	if err != nil {
		s.count = 0
		s.countKnown = true
		return nil
	}
	var list []Snapshot
	for _, e := range entries {
		if id, err := strconv.Atoi(e.Name()); err == nil && id > 0 {
			info, _ := e.Info()
			var ms int64
			if info != nil {
				ms = info.ModTime().UnixMilli()
			}
			list = append(list, Snapshot{ID: id, CreatedAt: ms, Kind: "copy"})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	s.count = len(list)
	s.countKnown = true
	return list
}

func (s *Store) Restore(id int) (string, error) {
	if id <= 0 {
		list := s.List()
		if len(list) == 0 {
			return "", fmt.Errorf("还没有任何快照，无法撤销")
		}
		id = list[len(list)-1].ID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gitDir != "" {
		return s.restoreGit(id)
	}
	return s.restoreCopy(id)
}

func (s *Store) restoreGit(id int) (string, error) {
	forgeDir := filepath.Join(s.gitDir, "forge")
	tmpIndex := filepath.Join(forgeDir, fmt.Sprintf("tmp-restore-%s-%d", s.sessionKey(), id))
	defer os.Remove(tmpIndex)
	env := map[string]string{"GIT_INDEX_FILE": tmpIndex}

	ref := fmt.Sprintf("%s/%d", s.gitRefPrefix(), id)
	treeOut, err := runGit(s.cwd, nil, "rev-parse", ref+"^{tree}")
	usedLegacyRef := false
	if err != nil {
		// Backward-compatible fallback for pre-namespaced checkpoints.
		legacyRef := fmt.Sprintf("refs/forge/checkpoints/%d", id)
		if legacyOut, lerr := runGit(s.cwd, nil, "rev-parse", legacyRef+"^{tree}"); lerr == nil {
			treeOut = legacyOut
			usedLegacyRef = true
		} else {
			return "", fmt.Errorf("未找到快照 #%d：%w", id, err)
		}
	}
	tree := strings.TrimSpace(treeOut)
	if _, err := runGit(s.cwd, env, "read-tree", tree); err != nil {
		return "", err
	}
	if _, err := runGit(s.cwd, env, "checkout-index", "-a", "-f"); err != nil {
		return "", err
	}
	namesOut, _ := runGit(s.cwd, nil, "ls-tree", "-r", "--name-only", tree)
	keep := map[string]bool{}
	for _, n := range strings.Split(namesOut, "\n") {
		n = strings.TrimSpace(n)
		if n != "" {
			keep[n] = true
		}
	}

	var manifest *manifestData
	sidecarDir := filepath.Join(s.copyRoot(), strconv.Itoa(id))
	if raw, err := os.ReadFile(filepath.Join(sidecarDir, manifestFileName)); err == nil {
		var m manifestData
		if json.Unmarshal(raw, &m) == nil {
			manifest = &m
		}
	}
	manifestSet := map[string]bool{}
	if manifest != nil {
		for _, f := range manifest.Files {
			manifestSet[f] = true
		}
	}

	untrackedOut, _ := runGit(s.cwd, nil, "ls-files", "--others", "--exclude-standard")
	removed := 0
	for _, rel := range strings.Split(untrackedOut, "\n") {
		rel = strings.TrimSpace(rel)
		if rel == "" || !deletable(rel) || keep[rel] || manifestSet[rel] {
			continue
		}
		if safe, err := security.ResolveWithin(s.cwd, rel); err == nil {
			if os.Remove(safe) == nil {
				removed++
			}
		}
	}
	idxPath := s.gitIndexPath(forgeDir, id)
	if usedLegacyRef {
		idxPath = filepath.Join(forgeDir, fmt.Sprintf("ck-%d.index", id))
	}
	if savedIdx, err := os.ReadFile(idxPath); err == nil {
		_ = writeFileAtomicMode(filepath.Join(s.gitDir, "index"), savedIdx, 0o600)
	}

	ignoredRestored, ignoredRemoved := s.restoreIgnoredSidecar(sidecarDir, keep, manifest, manifestSet)
	msg := fmt.Sprintf("已回到快照 #%d（恢复 %d 个文件", id, len(keep))
	if removed > 0 {
		msg += fmt.Sprintf("，删除 %d 个快照后新增的文件", removed)
	}
	if ignoredRestored > 0 || ignoredRemoved > 0 {
		msg += fmt.Sprintf("；ignored 恢复 %d 个", ignoredRestored)
		if ignoredRemoved > 0 {
			msg += fmt.Sprintf("，删除 %d 个新增", ignoredRemoved)
		}
	}
	msg += "）"
	return msg, nil
}

func (s *Store) restoreIgnoredSidecar(sidecarDir string, keep map[string]bool, manifest *manifestData, manifestSet map[string]bool) (restored, removed int) {
	if manifest == nil {
		return 0, 0
	}
	if manifest.Complete {
		if cur, ok := s.listIgnored(); ok {
			for _, rel := range cur {
				if manifestSet[rel] || keep[rel] || !deletable(rel) {
					continue
				}
				if safe, err := security.ResolveWithin(s.cwd, rel); err == nil {
					if os.Remove(safe) == nil {
						removed++
					}
				}
			}
		}
	}
	w := walkFiles(sidecarDir, manifestMaxFiles, manifestMaxDepth)
	for _, abs := range w.files {
		r, _ := filepath.Rel(sidecarDir, abs)
		rel := filepath.ToSlash(r)
		if rel == manifestFileName {
			continue
		}
		dest, err := security.ResolveWithin(s.cwd, rel)
		if err != nil {
			continue
		}
		if info, err := os.Lstat(dest); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
			continue
		}
		srcInfo, ierr := os.Lstat(abs)
		if ierr != nil || !srcInfo.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		if writeFileAtomicMode(dest, data, srcInfo.Mode().Perm()) == nil {
			restored++
		}
	}
	return restored, removed
}

func (s *Store) restoreCopy(id int) (string, error) {
	src := filepath.Join(s.copyRoot(), strconv.Itoa(id))
	if _, err := os.Stat(src); err != nil {
		return "", fmt.Errorf("没有找到快照 #%d", id)
	}
	var m manifestData
	hasManifest := false
	if raw, err := os.ReadFile(filepath.Join(src, manifestFileName)); err == nil {
		if json.Unmarshal(raw, &m) == nil {
			hasManifest = true
		}
	}
	present := map[string]bool{}
	for _, f := range m.Files {
		present[f] = true
	}
	removed := 0
	if hasManifest && m.Complete {
		cur := walkFiles(s.cwd, manifestMaxFiles, manifestMaxDepth)
		if cur.complete {
			for _, abs := range cur.files {
				r, _ := filepath.Rel(s.cwd, abs)
				rel := filepath.ToSlash(r)
				if present[rel] || !deletable(rel) {
					continue
				}
				if os.Remove(abs) == nil {
					removed++
				}
			}
		}
	}
	w := walkFiles(src, manifestMaxFiles, manifestMaxDepth)
	restored := 0
	for _, abs := range w.files {
		r, _ := filepath.Rel(src, abs)
		rel := filepath.ToSlash(r)
		if rel == manifestFileName {
			continue
		}
		dest, err := security.ResolveWithin(s.cwd, rel)
		if err != nil {
			continue
		}
		srcInfo, ierr := os.Lstat(abs)
		if ierr != nil || !srcInfo.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		if writeFileAtomicMode(dest, data, srcInfo.Mode().Perm()) == nil {
			restored++
		}
	}
	msg := fmt.Sprintf("已回到快照 #%d（恢复 %d 个文件", id, restored)
	if removed > 0 {
		msg += fmt.Sprintf("，删除 %d 个快照后新增的文件", removed)
	}
	msg += "）"
	return msg, nil
}
