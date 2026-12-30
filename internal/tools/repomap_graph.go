package tools

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	repoMapIdentRe    = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	repoMapGoImportRe = regexp.MustCompile(`"([^"]+)"`)
	repoMapJSImportRe = regexp.MustCompile(`(?:(?:from|import)\s+|require\s*\(\s*)['"]([^'"]+)['"]`)
	repoMapPyImportRe = regexp.MustCompile(`^\s*(?:from\s+([\w.]+)\s+import|import\s+([\w., ]+))`)
	repoMapRustUseRe  = regexp.MustCompile(`^\s*use\s+([\w:]+)`)
	repoMapCIncRe     = regexp.MustCompile(`^\s*#\s*include\s+["<]([^">]+)[">]`)
	repoMapJavaImpRe  = regexp.MustCompile(`^\s*import\s+(?:static\s+)?([\w.*]+)`)
)

// repoMapIdents collects the distinct identifier tokens in a source file. The
// tokens are matched against other files' declared symbols to build the
// cross-file reference graph.
func repoMapIdents(raw []byte) map[string]struct{} {
	out := map[string]struct{}{}
	for _, m := range repoMapIdentRe.FindAllString(string(raw), -1) {
		out[m] = struct{}{}
	}
	return out
}

// repoMapImportSpecs extracts raw import/include specifiers for a file.
func repoMapImportSpecs(path string, raw []byte) []string {
	lang := repoMapLangForPath(path)
	if lang == langUnknown {
		return nil
	}
	var specs []string
	inGoImportBlock := false
	for _, line := range splitSourceLines(string(raw)) {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "//") || strings.HasPrefix(trim, "/*") {
			continue
		}
		switch lang {
		case langGo:
			if strings.HasPrefix(trim, "import (") {
				inGoImportBlock = true
				continue
			}
			if inGoImportBlock {
				if strings.HasPrefix(trim, ")") {
					inGoImportBlock = false
					continue
				}
				if m := repoMapGoImportRe.FindStringSubmatch(trim); m != nil {
					specs = append(specs, m[1])
				}
				continue
			}
			if strings.HasPrefix(trim, "import ") {
				if m := repoMapGoImportRe.FindStringSubmatch(trim); m != nil {
					specs = append(specs, m[1])
				}
			}
		case langTSJS:
			if strings.Contains(trim, "import") || strings.Contains(trim, "require(") || strings.HasPrefix(trim, "export") {
				for _, m := range repoMapJSImportRe.FindAllStringSubmatch(trim, -1) {
					specs = append(specs, m[1])
				}
			}
		case langPython:
			if m := repoMapPyImportRe.FindStringSubmatch(trim); m != nil {
				if m[1] != "" {
					specs = append(specs, m[1])
				} else {
					for _, part := range strings.Split(m[2], ",") {
						part = strings.TrimSpace(part)
						if part != "" {
							specs = append(specs, part)
						}
					}
				}
			}
		case langRust:
			if m := repoMapRustUseRe.FindStringSubmatch(trim); m != nil {
				specs = append(specs, m[1])
			}
		case langC:
			if m := repoMapCIncRe.FindStringSubmatch(trim); m != nil {
				specs = append(specs, m[1])
			}
		case langJava:
			if m := repoMapJavaImpRe.FindStringSubmatch(trim); m != nil {
				specs = append(specs, m[1])
			}
		}
	}
	return specs
}

type repoMapEdge struct {
	to     int
	weight float64
}

// resolveRepoMapImport maps an import specifier from file `from` onto scanned
// file indices, using relative paths for JS/C/C++ and path-suffix matching for
// module/package imports (Go/Python/Rust/Java).
func resolveRepoMapImport(from string, spec string, byRel map[string]int, bySuffix map[string][]int) []int {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil
	}
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(from)))
	if dir == "." {
		dir = ""
	}
	tryRel := func(cand string) (int, bool) {
		cand = filepath.ToSlash(filepath.Clean(filepath.FromSlash(cand)))
		cand = strings.TrimPrefix(cand, "./")
		exts := []string{"", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py", ".go", ".rs", ".java", ".h", ".hpp", ".hh", ".c", ".cc", ".cpp"}
		for _, ext := range exts {
			if idx, ok := byRel[cand+ext]; ok {
				return idx, true
			}
			if idx, ok := byRel[cand+"/index"+ext]; ok {
				return idx, true
			}
		}
		return 0, false
	}
	if strings.HasPrefix(spec, ".") {
		base := dir
		if base == "" {
			base = "."
		}
		if idx, ok := tryRel(filepath.ToSlash(filepath.Join(base, spec))); ok {
			return []int{idx}
		}
		return nil
	}
	// Normalise module/package import paths into slash segments and try
	// progressively shorter suffixes against scanned file paths.
	norm := spec
	norm = strings.ReplaceAll(norm, "::", "/")
	norm = strings.ReplaceAll(norm, ".", "/")
	if strings.HasPrefix(norm, "crate/") {
		norm = strings.TrimPrefix(norm, "crate/")
	}
	norm = strings.Trim(norm, "/")
	parts := strings.Split(norm, "/")
	for k := len(parts); k >= 1; k-- {
		suffix := strings.Join(parts[len(parts)-k:], "/")
		if idxs, ok := bySuffix[suffix]; ok && len(idxs) > 0 {
			return idxs
		}
	}
	if idx, ok := tryRel(norm); ok {
		return []int{idx}
	}
	return nil
}

// repoMapImportance computes a weighted PageRank over the cross-file reference
// and import graph. Files referenced by many other files rank higher; query
// weighting is applied by the renderer.
func repoMapImportance(files []repoMapFile) []float64 {
	n := len(files)
	scores := make([]float64, n)
	if n == 0 {
		return scores
	}
	for i := range scores {
		scores[i] = 1.0 / float64(n)
	}
	if n == 1 {
		return scores
	}
	symOwners := map[string][]int{}
	byRel := make(map[string]int, n)
	bySuffix := map[string][]int{}
	for i, f := range files {
		rel := filepath.ToSlash(f.rel)
		byRel[rel] = i
		noExt := strings.TrimSuffix(rel, filepath.Ext(rel))
		byRel[noExt] = i
		parts := strings.Split(rel, "/")
		for k := 1; k <= len(parts) && k <= 5; k++ {
			suffix := strings.Join(parts[len(parts)-k:], "/")
			bySuffix[suffix] = append(bySuffix[suffix], i)
		}
		for _, sym := range f.syms {
			if sym.Name != "" {
				symOwners[sym.Name] = append(symOwners[sym.Name], i)
			}
		}
	}
	adj := make([][]repoMapEdge, n)
	addEdge := func(from, to int, w float64) {
		if from == to || to < 0 || to >= n {
			return
		}
		for k := range adj[from] {
			if adj[from][k].to == to {
				adj[from][k].weight += w
				return
			}
		}
		adj[from] = append(adj[from], repoMapEdge{to: to, weight: w})
	}
	for i, f := range files {
		// Cross-file symbol references.
		for ident := range f.idents {
			owners := symOwners[ident]
			if len(owners) == 0 {
				continue
			}
			for _, owner := range owners {
				if owner != i {
					addEdge(i, owner, 1.0)
				}
			}
		}
		// Import edges (weighted higher: explicit dependency).
		for _, spec := range f.imports {
			for _, target := range resolveRepoMapImport(f.rel, spec, byRel, bySuffix) {
				addEdge(i, target, 2.0)
			}
		}
	}
	// Dense PageRank iteration over the sparse graph.
	const damping = 0.85
	const iterations = 12
	ranks := make([]float64, n)
	next := make([]float64, n)
	for i := range ranks {
		ranks[i] = 1.0 / float64(n)
	}
	for iter := 0; iter < iterations; iter++ {
		for i := range next {
			next[i] = (1.0 - damping) / float64(n)
		}
		danglingMass := 0.0
		for i, edges := range adj {
			if len(edges) == 0 {
				danglingMass += ranks[i]
				continue
			}
			totalW := 0.0
			for _, e := range edges {
				totalW += e.weight
			}
			if totalW <= 0 {
				continue
			}
			for _, e := range edges {
				next[e.to] += damping * ranks[i] * (e.weight / totalW)
			}
		}
		if danglingMass > 0 {
			share := damping * danglingMass / float64(n)
			for i := range next {
				next[i] += share
			}
		}
		ranks, next = next, ranks
	}
	// Deterministic tie-break helper: copy into scores.
	copy(scores, ranks)
	return scores
}

// sortRepoMapCandidates applies score descending, then rel path ascending.
type repoMapCandidate struct {
	file  repoMapFile
	syms  []repoMapSymbol
	score float64
}

func sortRepoMapCandidates(list []repoMapCandidate) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].file.rel < list[j].file.rel
	})
}
