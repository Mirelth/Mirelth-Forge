package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

type lspTextEdit struct {
	Range   lspRange `json:"range"`
	NewText string   `json:"newText"`
}

type lspTextDocumentEdit struct {
	TextDocument struct {
		URI string `json:"uri"`
	} `json:"textDocument"`
	Edits []lspTextEdit `json:"edits"`
}

type lspWorkspaceEdit struct {
	Changes         map[string][]lspTextEdit `json:"changes,omitempty"`
	DocumentChanges []json.RawMessage        `json:"documentChanges,omitempty"`
}

type lspCodeAction struct {
	Title       string            `json:"title"`
	Kind        string            `json:"kind,omitempty"`
	Edit        *lspWorkspaceEdit `json:"edit,omitempty"`
	IsPreferred bool              `json:"isPreferred,omitempty"`
	Data        json.RawMessage   `json:"data,omitempty"`
	Command     json.RawMessage   `json:"command,omitempty"`
}

func uriToLocalPath(rawURI string) (string, error) {
	u, err := url.Parse(rawURI)
	if err != nil {
		return "", err
	}
	if u.Scheme != "file" {
		return "", fmt.Errorf("不支持非 file:// URI：%s", rawURI)
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.FromSlash(p), nil
}

type lspResourceOp struct {
	Kind    string `json:"kind"`
	URI     string `json:"uri,omitempty"`
	OldURI  string `json:"oldUri,omitempty"`
	NewURI  string `json:"newUri,omitempty"`
	Options *struct {
		Overwrite      bool `json:"overwrite,omitempty"`
		IgnoreIfExists bool `json:"ignoreIfExists,omitempty"`
		Recursive      bool `json:"recursive,omitempty"`
	} `json:"options,omitempty"`
}

func collectResourceOps(edit lspWorkspaceEdit) []lspResourceOp {
	var ops []lspResourceOp
	for _, raw := range edit.DocumentChanges {
		var op lspResourceOp
		if json.Unmarshal(raw, &op) == nil && (op.Kind == "create" || op.Kind == "rename" || op.Kind == "delete") {
			ops = append(ops, op)
		}
	}
	return ops
}

func collectWorkspaceChanges(edit lspWorkspaceEdit) map[string][]lspTextEdit {
	merged := make(map[string][]lspTextEdit, len(edit.Changes)+len(edit.DocumentChanges))
	for uri, edits := range edit.Changes {
		if len(edits) > 0 {
			merged[uri] = append(merged[uri], edits...)
		}
	}
	for _, raw := range edit.DocumentChanges {
		var tde lspTextDocumentEdit
		if json.Unmarshal(raw, &tde) == nil && tde.TextDocument.URI != "" && len(tde.Edits) > 0 {
			merged[tde.TextDocument.URI] = append(merged[tde.TextDocument.URI], tde.Edits...)
		}
	}
	return merged
}

func utf16ColToByteOffset(line string, colUTF16 int) int {
	if colUTF16 <= 0 {
		return 0
	}
	units := 0
	for i, r := range line {
		if units >= colUTF16 {
			return i
		}
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	return len(line)
}

func lspPosToOffset(text string, lineStarts []int, pos lspPosition) int {
	if pos.Line < 0 {
		return 0
	}
	if pos.Line >= len(lineStarts) {
		return len(text)
	}
	start := lineStarts[pos.Line]
	end := len(text)
	if pos.Line+1 < len(lineStarts) {
		end = lineStarts[pos.Line+1]
	}
	lineText := strings.TrimSuffix(text[start:end], "\n")
	return start + utf16ColToByteOffset(lineText, pos.Character)
}

func computeLineStarts(text string) []int {
	starts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func applyTextEditsInMemory(original string, edits []lspTextEdit) string {
	norm := strings.ReplaceAll(original, "\r\n", "\n")
	sorted := append([]lspTextEdit(nil), edits...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Range.Start.Line != sorted[j].Range.Start.Line {
			return sorted[i].Range.Start.Line > sorted[j].Range.Start.Line
		}
		return sorted[i].Range.Start.Character > sorted[j].Range.Start.Character
	})
	cur := norm
	for _, ed := range sorted {
		starts := computeLineStarts(cur)
		s := lspPosToOffset(cur, starts, ed.Range.Start)
		e := lspPosToOffset(cur, starts, ed.Range.End)
		if s > e {
			s, e = e, s
		}
		if s < 0 {
			s = 0
		}
		if e > len(cur) {
			e = len(cur)
		}
		repl := strings.ReplaceAll(ed.NewText, "\r\n", "\n")
		cur = cur[:s] + repl + cur[e:]
	}
	return cur
}

// ApplyWorkspaceEdit applies an LSP WorkspaceEdit atomically across workspace
// files, including text edits and create/rename/delete resource operations.
// Every target URI must resolve inside cwd; out-of-workspace edits fail closed
// before any file is written.
func ApplyWorkspaceEdit(cwd string, edit lspWorkspaceEdit) ([]string, int, error) {
	byURI := collectWorkspaceChanges(edit)
	resOps := collectResourceOps(edit)
	if len(byURI) == 0 && len(resOps) == 0 {
		return nil, 0, nil
	}

	// Validate resource operations up front so out-of-workspace paths fail
	// before mutating disk.
	type preparedOp struct {
		kind           string
		abs            string
		newAbs         string
		disp           string
		overwrite      bool
		ignoreIfExists bool
		existed        bool
		origData       []byte
		origMode       os.FileMode
	}
	prepOps := make([]preparedOp, 0, len(resOps))
	for _, op := range resOps {
		switch op.Kind {
		case "create":
			localPath, err := uriToLocalPath(op.URI)
			if err != nil {
				return nil, 0, err
			}
			abs, err := security.ResolveWithin(cwd, localPath)
			if err != nil {
				return nil, 0, fmt.Errorf("拒绝创建工作区外文件 %s：%w", localPath, err)
			}
			po := preparedOp{kind: "create", abs: abs, disp: security.RelativeDisplay(cwd, abs)}
			if op.Options != nil {
				po.overwrite = op.Options.Overwrite
				po.ignoreIfExists = op.Options.IgnoreIfExists
			}
			if raw, rerr := os.ReadFile(abs); rerr == nil {
				po.existed = true
				po.origData = raw
				if st, serr := os.Stat(abs); serr == nil {
					po.origMode = st.Mode().Perm()
				}
			}
			prepOps = append(prepOps, po)
		case "rename":
			oldLocal, err := uriToLocalPath(op.OldURI)
			if err != nil {
				return nil, 0, err
			}
			newLocal, err := uriToLocalPath(op.NewURI)
			if err != nil {
				return nil, 0, err
			}
			oldAbs, err := security.ResolveWithin(cwd, oldLocal)
			if err != nil {
				return nil, 0, fmt.Errorf("拒绝重命名工作区外文件 %s：%w", oldLocal, err)
			}
			newAbs, err := security.ResolveWithin(cwd, newLocal)
			if err != nil {
				return nil, 0, fmt.Errorf("拒绝重命名至工作区外 %s：%w", newLocal, err)
			}
			po := preparedOp{kind: "rename", abs: oldAbs, newAbs: newAbs, disp: security.RelativeDisplay(cwd, newAbs)}
			if op.Options != nil {
				po.overwrite = op.Options.Overwrite
				po.ignoreIfExists = op.Options.IgnoreIfExists
			}
			if raw, rerr := os.ReadFile(newAbs); rerr == nil {
				po.existed = true
				po.origData = raw
				if st, serr := os.Stat(newAbs); serr == nil {
					po.origMode = st.Mode().Perm()
				}
			}
			prepOps = append(prepOps, po)
		case "delete":
			localPath, err := uriToLocalPath(op.URI)
			if err != nil {
				return nil, 0, err
			}
			abs, err := security.ResolveWithin(cwd, localPath)
			if err != nil {
				return nil, 0, fmt.Errorf("拒绝删除工作区外文件 %s：%w", localPath, err)
			}
			po := preparedOp{kind: "delete", abs: abs, disp: security.RelativeDisplay(cwd, abs)}
			if raw, rerr := os.ReadFile(abs); rerr == nil {
				po.existed = true
				po.origData = raw
				if st, serr := os.Stat(abs); serr == nil {
					po.origMode = st.Mode().Perm()
				}
			}
			prepOps = append(prepOps, po)
		}
	}

	// Track files created/renamed so text edits targeting them resolve correctly
	// after resource ops run.
	createdSet := map[string]bool{}
	renamedFrom := map[string]string{}
	for _, po := range prepOps {
		switch po.kind {
		case "create":
			createdSet[po.abs] = true
		case "rename":
			renamedFrom[po.newAbs] = po.abs
		}
	}

	uris := make([]string, 0, len(byURI))
	for uri := range byURI {
		uris = append(uris, uri)
	}
	sort.Strings(uris)

	type preparedFile struct {
		abs  string
		disp string
		out  []byte
		perm os.FileMode
		cnt  int
	}
	prepared := make([]preparedFile, 0, len(uris))
	totalEdits := 0
	for _, uri := range uris {
		localPath, err := uriToLocalPath(uri)
		if err != nil {
			return nil, 0, err
		}
		abs, err := security.ResolveWithin(cwd, localPath)
		if err != nil {
			return nil, 0, fmt.Errorf("拒绝修改工作区外文件 %s：%w", localPath, err)
		}
		readAbs := abs
		if src, ok := renamedFrom[abs]; ok {
			readAbs = src
		}
		raw, err := os.ReadFile(readAbs)
		perm := os.FileMode(0o644)
		if err != nil {
			if os.IsNotExist(err) && createdSet[abs] {
				raw = nil
			} else {
				return nil, 0, err
			}
		} else if st, serr := os.Stat(readAbs); serr == nil {
			perm = st.Mode().Perm()
		}
		format := textutil.DetectTextFormat(raw)
		if format.Encoding == "latin1" {
			format.Encoding = ""
		}
		original := string(raw)
		if format.Encoding != "" {
			original = format.Decode(raw)
		}
		edits := byURI[uri]
		updated := applyTextEditsInMemory(original, edits)
		if format.CRLF {
			updated = textutil.NormalizeNewlines(updated, true)
		} else if !strings.Contains(original, "\r") {
			updated = textutil.NormalizeNewlines(updated, false)
		}
		out := []byte(updated)
		if format.Encoding != "" {
			encoded, encErr := format.Encode(updated)
			if encErr != nil {
				return nil, 0, encErr
			}
			out = encoded
		}
		prepared = append(prepared, preparedFile{
			abs:  abs,
			disp: security.RelativeDisplay(cwd, abs),
			out:  out,
			perm: perm,
			cnt:  len(edits),
		})
		totalEdits += len(edits)
	}

	// Execute resource ops with rollback ledger.
	appliedOps := 0
	rollbackOps := func() {
		for i := appliedOps - 1; i >= 0; i-- {
			po := prepOps[i]
			switch po.kind {
			case "create":
				if po.existed {
					perm := po.origMode
					if perm == 0 {
						perm = 0o644
					}
					_ = os.WriteFile(po.abs, po.origData, perm)
				} else {
					_ = os.Remove(po.abs)
				}
			case "rename":
				_ = os.Rename(po.newAbs, po.abs)
				if po.existed {
					perm := po.origMode
					if perm == 0 {
						perm = 0o644
					}
					_ = os.WriteFile(po.newAbs, po.origData, perm)
				}
			case "delete":
				if po.existed {
					perm := po.origMode
					if perm == 0 {
						perm = 0o644
					}
					_ = os.MkdirAll(filepath.Dir(po.abs), 0o755)
					_ = os.WriteFile(po.abs, po.origData, perm)
				}
			}
		}
	}
	changed := make([]string, 0, len(prepOps)+len(prepared))
	seenDisp := map[string]bool{}
	addChanged := func(d string) {
		if d != "" && !seenDisp[d] {
			seenDisp[d] = true
			changed = append(changed, d)
		}
	}
	for _, po := range prepOps {
		switch po.kind {
		case "create":
			if po.existed && !po.overwrite {
				if po.ignoreIfExists {
					continue
				}
				rollbackOps()
				return nil, totalEdits, fmt.Errorf("文件已存在且未允许覆盖：%s", po.disp)
			}
			if err := os.MkdirAll(filepath.Dir(po.abs), 0o755); err != nil {
				rollbackOps()
				return nil, totalEdits, err
			}
			if err := os.WriteFile(po.abs, nil, 0o644); err != nil {
				rollbackOps()
				return nil, totalEdits, err
			}
			appliedOps++
			totalEdits++
			addChanged(po.disp)
		case "rename":
			if po.existed && !po.overwrite {
				if po.ignoreIfExists {
					continue
				}
				rollbackOps()
				return nil, totalEdits, fmt.Errorf("目标文件已存在且未允许覆盖：%s", po.disp)
			}
			if err := os.MkdirAll(filepath.Dir(po.newAbs), 0o755); err != nil {
				rollbackOps()
				return nil, totalEdits, err
			}
			if err := os.Rename(po.abs, po.newAbs); err != nil {
				rollbackOps()
				return nil, totalEdits, err
			}
			appliedOps++
			totalEdits++
			addChanged(po.disp)
		case "delete":
			if !po.existed {
				continue
			}
			if err := os.Remove(po.abs); err != nil {
				rollbackOps()
				return nil, totalEdits, err
			}
			appliedOps++
			totalEdits++
			addChanged(po.disp)
		}
	}

	// Snapshot originals so a mid-apply write failure rolls back every file
	// already written (multi-file edits are all-or-nothing).
	originals := make(map[string][]byte, len(prepared))
	modes := make(map[string]os.FileMode, len(prepared))
	for _, pf := range prepared {
		if raw, rerr := os.ReadFile(pf.abs); rerr == nil {
			originals[pf.abs] = raw
			if st, serr := os.Stat(pf.abs); serr == nil {
				modes[pf.abs] = st.Mode().Perm()
			}
		}
	}
	rollback := func(upTo int) {
		for i := 0; i <= upTo && i < len(prepared); i++ {
			pf := prepared[i]
			if orig, ok := originals[pf.abs]; ok {
				perm := modes[pf.abs]
				if perm == 0 {
					perm = 0o644
				}
				_ = os.WriteFile(pf.abs, orig, perm)
			} else {
				_ = os.Remove(pf.abs)
			}
		}
		rollbackOps()
	}
	for i, pf := range prepared {
		perm := modes[pf.abs]
		if perm == 0 {
			perm = pf.perm
		}
		if perm == 0 {
			perm = 0o644
		}
		if err := os.WriteFile(pf.abs, pf.out, perm); err != nil {
			rollback(i - 1)
			return nil, totalEdits, fmt.Errorf("写入 %s 失败，已回滚本次 WorkspaceEdit：%w", pf.disp, err)
		}
		addChanged(pf.disp)
	}
	return changed, totalEdits, nil
}

func findWorkspaceLSPHint(cwd string) string {
	skip := map[string]bool{
		".git": true, "node_modules": true, "vendor": true, "dist": true,
		"build": true, "target": true, ".venv": true, "__pycache__": true,
	}
	found := ""
	_ = filepath.WalkDir(cwd, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found != "" {
			return fs.SkipDir
		}
		if d.IsDir() {
			if path != cwd && skip[d.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if _, ok := SpecFor(path); ok {
			found = path
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func formatWorkspaceSymbols(cwd string, syms []lspSymbolInfo, query string, maxCount int) string {
	if len(syms) == 0 {
		return fmt.Sprintf("未找到匹配 %q 的工作区符号", query)
	}
	if maxCount <= 0 {
		maxCount = 30
	}
	var sb strings.Builder
	limit := len(syms)
	if limit > maxCount {
		limit = maxCount
	}
	for i := 0; i < limit; i++ {
		s := syms[i]
		disp := uriToDisplayPath(cwd, s.Location.URI)
		fmt.Fprintf(&sb, "- %s (%s) — %s:%d:%d\n",
			s.Name, symbolKindName(s.Kind), disp,
			s.Location.Range.Start.Line+1, s.Location.Range.Start.Character+1)
	}
	if len(syms) > limit {
		fmt.Fprintf(&sb, "… 仅显示前 %d/%d 个符号", limit, len(syms))
	}
	return strings.TrimRight(sb.String(), "\n")
}

// WorkspaceSymbols queries workspace/symbol across the project. When pathHint
// is empty, the first supported source file in cwd selects the language server.
func WorkspaceSymbols(ctx context.Context, cwd, query, pathHint string) (string, error) {
	hint := strings.TrimSpace(pathHint)
	if hint == "" {
		hint = findWorkspaceLSPHint(cwd)
	}
	if hint == "" {
		return "", fmt.Errorf("未在工作区找到支持 LSP 的源码文件（可传入 path 参数指定）")
	}
	client, _, _, err := acquireDocClient(ctx, cwd, hint)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "workspace/symbol", map[string]any{"query": query})
	if err != nil {
		return "", err
	}
	var syms []lspSymbolInfo
	if err := json.Unmarshal(raw, &syms); err != nil {
		return "", fmt.Errorf("解析 workspace/symbol 响应失败：%w", err)
	}
	return formatWorkspaceSymbols(cwd, syms, query, 30), nil
}

// RenameSymbol invokes textDocument/rename and applies the returned workspace
// edit across files inside cwd.
func RenameSymbol(ctx context.Context, cwd, target string, line, col int, newName string) (string, error) {
	if strings.TrimSpace(newName) == "" {
		return "", fmt.Errorf("new_name 不能为空")
	}
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/rename", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
		"newName":      newName,
	})
	if err != nil {
		return "", err
	}
	trim := strings.TrimSpace(string(raw))
	if trim == "" || trim == "null" {
		return "LSP 未返回任何重命名变更", nil
	}
	var edit lspWorkspaceEdit
	if err := json.Unmarshal(raw, &edit); err != nil {
		return "", fmt.Errorf("解析 rename WorkspaceEdit 失败：%w", err)
	}
	changed, total, err := ApplyWorkspaceEdit(cwd, edit)
	if err != nil {
		return "", err
	}
	if len(changed) == 0 {
		return "LSP 重命名未产生文件变更", nil
	}
	return fmt.Sprintf("✓ 已重命名为 %q（%d 个文件，%d 处修改）：%s", newName, len(changed), total, strings.Join(changed, ", ")), nil
}

// CodeActions queries textDocument/codeAction for a 1-based range. When
// applyIndex <= 0 it lists available actions; when > 0 it applies the
// 1-based selected action's WorkspaceEdit inside cwd.
func CodeActions(ctx context.Context, cwd, target string, startLine, startCol, endLine, endCol, applyIndex int) (string, error) {
	if startLine < 1 {
		startLine = 1
	}
	if startCol < 1 {
		startCol = 1
	}
	if endLine < startLine {
		endLine = startLine
	}
	if endCol < 1 {
		endCol = startCol
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client.mu.Lock()
	cachedDiags := append([]Diagnostic(nil), client.diags[uriKey(uri)]...)
	client.mu.Unlock()
	if cachedDiags == nil {
		cachedDiags = []Diagnostic{}
	}
	raw, err := client.request(qCtx, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"range": map[string]any{
			"start": map[string]any{"line": startLine - 1, "character": startCol - 1},
			"end":   map[string]any{"line": endLine - 1, "character": endCol - 1},
		},
		"context": map[string]any{"diagnostics": cachedDiags},
	})
	if err != nil {
		return "", err
	}
	var rawActions []json.RawMessage
	if err := json.Unmarshal(raw, &rawActions); err != nil {
		return "", fmt.Errorf("解析 codeAction 响应失败：%w", err)
	}
	actions := make([]lspCodeAction, 0, len(rawActions))
	for _, ra := range rawActions {
		var a lspCodeAction
		if err := json.Unmarshal(ra, &a); err != nil {
			return "", fmt.Errorf("解析 codeAction 响应失败：%w", err)
		}
		actions = append(actions, a)
	}
	if len(actions) == 0 {
		return "当前位置没有可用的 LSP code actions", nil
	}
	if applyIndex <= 0 {
		var sb strings.Builder
		sb.WriteString("可用 LSP code actions（传入 apply_index 应用对应项）：\n")
		for i, a := range actions {
			meta := ""
			if a.Kind != "" {
				meta = " [" + a.Kind + "]"
			}
			editable := "（需客户端命令，暂不可直接应用）"
			if a.Edit != nil && len(collectWorkspaceChanges(*a.Edit)) > 0 {
				editable = "（可应用 edit）"
			} else if len(a.Data) > 0 {
				editable = "（可通过 codeAction/resolve 解析）"
			}
			fmt.Fprintf(&sb, "%d. %s%s %s\n", i+1, a.Title, meta, editable)
		}
		return strings.TrimRight(sb.String(), "\n"), nil
	}
	if applyIndex > len(actions) {
		return "", fmt.Errorf("apply_index=%d 超出范围（共 %d 项）", applyIndex, len(actions))
	}
	selected := actions[applyIndex-1]
	if selected.Edit == nil {
		// LSP codeAction/resolve: servers commonly return lightweight actions
		// with data and only materialize the WorkspaceEdit on resolve.
		var resolveParams any
		if len(rawActions[applyIndex-1]) > 0 {
			_ = json.Unmarshal(rawActions[applyIndex-1], &resolveParams)
		}
		resolvedRaw, rerr := client.request(qCtx, "codeAction/resolve", resolveParams)
		if rerr != nil {
			return "", fmt.Errorf("codeAction/resolve 失败：%w", rerr)
		}
		var resolved lspCodeAction
		if json.Unmarshal(resolvedRaw, &resolved) == nil && resolved.Edit != nil {
			selected = resolved
		}
	}
	if selected.Edit == nil {
		return "", fmt.Errorf("所选 code action %q 不包含可直接应用的 WorkspaceEdit", selected.Title)
	}
	changed, total, err := ApplyWorkspaceEdit(cwd, *selected.Edit)
	if err != nil {
		return "", err
	}
	if len(changed) == 0 {
		return fmt.Sprintf("code action %q 未产生文件变更", selected.Title), nil
	}
	return fmt.Sprintf("✓ 已应用 code action %q（%d 个文件，%d 处修改）：%s", selected.Title, len(changed), total, strings.Join(changed, ", ")), nil
}
