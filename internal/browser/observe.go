package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Redacted replaces values read from password fields. It is also the only
// value observe ever reports for such a field.
const Redacted = "[REDACTED]"

// Target selects one element for click/fill/extract. Exactly one addressing
// style is normally used, in this precedence order: Ref, Selector, Role/Name,
// Text. Role, Name and Text match case-insensitively against the accessibility
// tree; Text falls back to a DOM text search when no interactive node matches.
type Target struct {
	Ref      string
	Selector string
	Role     string
	Name     string
	Text     string
}

// Empty reports whether the target addresses nothing.
func (t Target) Empty() bool {
	return strings.TrimSpace(t.Ref) == "" && strings.TrimSpace(t.Selector) == "" &&
		strings.TrimSpace(t.Role) == "" && strings.TrimSpace(t.Name) == "" && strings.TrimSpace(t.Text) == ""
}

func (t Target) describe() string {
	switch {
	case strings.TrimSpace(t.Ref) != "":
		return t.Ref
	case strings.TrimSpace(t.Selector) != "":
		return t.Selector
	case strings.TrimSpace(t.Role) != "" || strings.TrimSpace(t.Name) != "":
		return fmt.Sprintf("role=%q name=%q", t.Role, t.Name)
	default:
		return fmt.Sprintf("text=%q", t.Text)
	}
}

// Element is one interactive node from the accessibility tree. Ref is stable
// for the lifetime of the current document; Value is populated only for
// password fields, and only as Redacted.
type Element struct {
	Ref       string `json:"ref"`
	Role      string `json:"role"`
	Name      string `json:"name,omitempty"`
	Tag       string `json:"tag,omitempty"`
	Type      string `json:"type,omitempty"`
	Value     string `json:"value,omitempty"`
	Href      string `json:"href,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
	Checked   *bool  `json:"checked,omitempty"`
	Sensitive bool   `json:"-"`
}

// refInfo is the resolution data behind one @eN ref.
type refInfo struct {
	backendID int
	role      string
	name      string
	tag       string
	typ       string
	sensitive bool
}

// interactiveRoles are the accessibility roles exposed by observe. They cover
// controls a browser program can meaningfully click, fill or read.
var interactiveRoles = map[string]bool{
	"button":           true,
	"link":             true,
	"textbox":          true,
	"searchbox":        true,
	"checkbox":         true,
	"radio":            true,
	"combobox":         true,
	"listbox":          true,
	"option":           true,
	"menuitem":         true,
	"menuitemcheckbox": true,
	"menuitemradio":    true,
	"slider":           true,
	"spinbutton":       true,
	"switch":           true,
	"tab":              true,
	"treeitem":         true,
}

type axValue struct {
	Type  string `json:"type"`
	Value any    `json:"value"`
}

type axProperty struct {
	Name  string  `json:"name"`
	Value axValue `json:"value"`
}

type axNode struct {
	NodeID           string       `json:"nodeId"`
	Ignored          bool         `json:"ignored"`
	Role             *axValue     `json:"role"`
	Name             *axValue     `json:"name"`
	Properties       []axProperty `json:"properties"`
	BackendDOMNodeID int          `json:"backendDOMNodeId"`
}

type axTree struct {
	Nodes []axNode `json:"nodes"`
}

type domNode struct {
	NodeID          int       `json:"nodeId"`
	BackendNodeID   int       `json:"backendNodeId"`
	NodeType        int       `json:"nodeType"`
	NodeName        string    `json:"nodeName"`
	Attributes      []string  `json:"attributes"`
	Children        []domNode `json:"children"`
	ShadowRoots     []domNode `json:"shadowRoots"`
	ContentDocument *domNode  `json:"contentDocument"`
}

type domDocument struct {
	Root domNode `json:"root"`
}

func axString(v *axValue) string {
	if v == nil || v.Value == nil {
		return ""
	}
	if s, ok := v.Value.(string); ok {
		return s
	}
	return fmt.Sprint(v.Value)
}

func axBool(n axNode, name string) bool {
	for _, p := range n.Properties {
		if p.Name != name {
			continue
		}
		if b, ok := p.Value.Value.(bool); ok {
			return b
		}
	}
	return false
}

func attrMap(attrs []string) map[string]string {
	m := make(map[string]string, len(attrs)/2)
	for i := 0; i+1 < len(attrs); i += 2 {
		m[strings.ToLower(attrs[i])] = attrs[i+1]
	}
	return m
}

func indexDOM(n domNode, out map[int]domNode) {
	if n.BackendNodeID != 0 {
		out[n.BackendNodeID] = n
	}
	for _, c := range n.Children {
		indexDOM(c, out)
	}
	for _, c := range n.ShadowRoots {
		indexDOM(c, out)
	}
	if n.ContentDocument != nil {
		indexDOM(*n.ContentDocument, out)
	}
}

// documentToken identifies the current document. Chrome hands out a new
// frontend nodeId for the root on every getDocument call, so only the backend
// node id is stable within one document; it changes when the document does.
func documentToken(root domNode) string {
	if root.BackendNodeID != 0 {
		return fmt.Sprintf("doc-%d", root.BackendNodeID)
	}
	return fmt.Sprintf("doc-node-%d", root.NodeID)
}

func (s *Session) domDocument(ctx context.Context, depth int) (*domDocument, error) {
	res, err := s.cdp.call(ctx, "DOM.getDocument", map[string]any{"depth": depth, "pierce": true})
	if err != nil {
		return nil, err
	}
	var doc domDocument
	if err := json.Unmarshal(res, &doc); err != nil {
		return nil, fmt.Errorf("解析 DOM 树失败：%w", err)
	}
	return &doc, nil
}

func (s *Session) axTree(ctx context.Context) (*axTree, error) {
	res, err := s.cdp.call(ctx, "Accessibility.getFullAXTree", map[string]any{"depth": -1})
	if err != nil {
		return nil, err
	}
	var tree axTree
	if err := json.Unmarshal(res, &tree); err != nil {
		return nil, fmt.Errorf("解析无障碍树失败：%w", err)
	}
	return &tree, nil
}

// ensureDocument refreshes the document identity and drops refs if the page
// navigated since the last observe. Ref lookups call it first so a stale ref is
// rejected instead of silently resolving in the new document.
func (s *Session) ensureDocument(ctx context.Context) (string, error) {
	doc, err := s.domDocument(ctx, 0)
	if err != nil {
		return "", err
	}
	token := documentToken(doc.Root)
	s.refMu.Lock()
	s.ensureRefStateLocked(token)
	s.refMu.Unlock()
	return token, nil
}

// ensureRefStateLocked resets the ref registry when the document token changes.
func (s *Session) ensureRefStateLocked(token string) {
	if s.refs == nil {
		s.refs = map[int]string{}
		s.refInfo = map[string]refInfo{}
	}
	if token == "" || token == s.docToken {
		return
	}
	s.docToken = token
	s.refs = map[int]string{}
	s.refInfo = map[string]refInfo{}
	s.nextRef = 0
}

func (s *Session) refForLocked(backendID int, info refInfo) string {
	if ref, ok := s.refs[backendID]; ok {
		s.refInfo[ref] = info
		return ref
	}
	s.nextRef++
	ref := fmt.Sprintf("@e%d", s.nextRef)
	s.refs[backendID] = ref
	s.refInfo[ref] = info
	return ref
}

// Observe lists the interactive elements of the current document and assigns
// stable @eN refs. Refs are reused for the same DOM node across calls and are
// reset (starting again at @e1) after a navigation.
func (s *Session) Observe(ctx context.Context) ([]Element, error) {
	doc, err := s.domDocument(ctx, -1)
	if err != nil {
		return nil, err
	}
	tree, err := s.axTree(ctx)
	if err != nil {
		return nil, err
	}
	byBackend := map[int]domNode{}
	indexDOM(doc.Root, byBackend)
	token := documentToken(doc.Root)

	s.refMu.Lock()
	defer s.refMu.Unlock()
	s.ensureRefStateLocked(token)

	out := make([]Element, 0, len(tree.Nodes))
	seen := map[int]bool{}
	for _, n := range tree.Nodes {
		if n.Ignored {
			continue
		}
		id := n.BackendDOMNodeID
		if id == 0 || seen[id] {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(axString(n.Role)))
		if !interactiveRoles[role] {
			continue
		}
		elem := Element{Role: role, Name: strings.TrimSpace(axString(n.Name))}
		node, hasDOM := byBackend[id]
		var attrs map[string]string
		if hasDOM {
			elem.Tag = strings.ToLower(strings.TrimSpace(node.NodeName))
			attrs = attrMap(node.Attributes)
			elem.Type = strings.ToLower(strings.TrimSpace(attrs["type"]))
			elem.Href = attrs["href"]
			if _, ok := attrs["disabled"]; ok {
				elem.Disabled = true
			}
			if _, ok := attrs["checked"]; ok {
				checked := true
				elem.Checked = &checked
			}
		}
		sensitive := axBool(n, "protected") || (elem.Tag == "input" && elem.Type == "password")
		if sensitive {
			// Password values never leave the page: report only the marker.
			elem.Sensitive = true
			elem.Type = "password"
			elem.Value = Redacted
		}
		if elem.Name == "" && elem.Tag == "" {
			continue
		}
		seen[id] = true
		elem.Ref = s.refForLocked(id, refInfo{
			backendID: id,
			role:      elem.Role,
			name:      elem.Name,
			tag:       elem.Tag,
			typ:       elem.Type,
			sensitive: sensitive,
		})
		out = append(out, elem)
	}
	return out, nil
}

func matchElement(elements []Element, t Target) *Element {
	role := strings.ToLower(strings.TrimSpace(t.Role))
	name := strings.ToLower(strings.TrimSpace(t.Name))
	text := strings.ToLower(strings.TrimSpace(t.Text))
	for i := range elements {
		e := &elements[i]
		if role != "" && strings.ToLower(e.Role) != role {
			continue
		}
		if name != "" && !strings.Contains(strings.ToLower(e.Name), name) {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(e.Name), text) {
			continue
		}
		return e
	}
	return nil
}

// targetRef is a resolved element handle.
type targetRef struct {
	objectID  string
	sensitive bool
	label     string
}

func (s *Session) resolveRef(ctx context.Context, ref string) (*targetRef, error) {
	if _, err := s.ensureDocument(ctx); err != nil {
		return nil, err
	}
	s.refMu.Lock()
	info, ok := s.refInfo[ref]
	s.refMu.Unlock()
	if !ok {
		return nil, fmt.Errorf("ref %s 已失效（页面已导航或该元素已移除），请重新调用 observe 获取新 ref", ref)
	}
	objectID, err := s.resolveBackend(ctx, info.backendID)
	if err != nil {
		return nil, fmt.Errorf("ref %s 无法解析：%w", ref, err)
	}
	return &targetRef{objectID: objectID, sensitive: info.sensitive, label: ref}, nil
}

func (s *Session) resolveBackend(ctx context.Context, backendID int) (string, error) {
	res, err := s.cdp.call(ctx, "DOM.resolveNode", map[string]any{"backendNodeId": backendID})
	if err != nil {
		return "", err
	}
	var out struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	if out.Object.ObjectID == "" {
		return "", fmt.Errorf("元素节点已不存在")
	}
	return out.Object.ObjectID, nil
}

type elementMeta struct {
	Password bool   `json:"password"`
	Tag      string `json:"tag"`
	Disabled bool   `json:"disabled"`
}

const jsElementMeta = `function(){ /*forge:meta*/
  return {
    password: !!(this.type && String(this.type).toLowerCase() === 'password'),
    tag: (this.tagName || '').toLowerCase(),
    disabled: !!this.disabled
  };
}`

func (s *Session) metadata(ctx context.Context, objectID string) (*elementMeta, error) {
	raw, err := s.callFunction(ctx, objectID, jsElementMeta)
	if err != nil {
		return nil, err
	}
	var meta elementMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, fmt.Errorf("读取元素属性失败：%w", err)
	}
	return &meta, nil
}

// resolve maps a Target to a concrete element handle. Ref and Selector resolve
// directly; Role/Name/Text match the accessibility tree, and Text additionally
// falls back to a DOM text search so plain non-control elements work.
func (s *Session) resolve(ctx context.Context, t Target) (*targetRef, error) {
	if t.Empty() {
		return nil, fmt.Errorf("需要 ref、selector、role/name 或 text 之一来定位元素")
	}
	if ref := strings.TrimSpace(t.Ref); ref != "" {
		return s.resolveRef(ctx, ref)
	}
	if sel := strings.TrimSpace(t.Selector); sel != "" {
		objectID, err := s.evalObject(ctx, fmt.Sprintf(`/*forge:eval:query*/document.querySelector(%s)`, jsString(sel)))
		if err != nil {
			return nil, err
		}
		if objectID == "" {
			return nil, fmt.Errorf("未找到元素：%s", sel)
		}
		meta, err := s.metadata(ctx, objectID)
		if err != nil {
			return nil, err
		}
		return &targetRef{objectID: objectID, sensitive: meta.Password, label: sel}, nil
	}
	elements, err := s.Observe(ctx)
	if err != nil {
		return nil, err
	}
	if match := matchElement(elements, t); match != nil {
		return s.resolveRef(ctx, match.Ref)
	}
	if strings.TrimSpace(t.Text) != "" {
		objectID, err := s.locateByText(ctx, strings.TrimSpace(t.Text))
		if err != nil {
			return nil, err
		}
		if objectID != "" {
			meta, err := s.metadata(ctx, objectID)
			if err != nil {
				return nil, err
			}
			return &targetRef{objectID: objectID, sensitive: meta.Password, label: t.describe()}, nil
		}
	}
	return nil, fmt.Errorf("未找到匹配元素（%s）", t.describe())
}

// locateByText finds the interactive ancestor of the deepest element whose
// visible text contains needle.
func (s *Session) locateByText(ctx context.Context, needle string) (string, error) {
	expr := fmt.Sprintf(`(() => { /*forge:eval:locate-text*/
  const needle = %s;
  const interactive = 'a,button,input,select,textarea,summary,[role=button],[role=link],[role=tab],[role=menuitem],[role=option],[role=switch]';
  const all = Array.from(document.querySelectorAll('body *'));
  let best = null;
  for (const el of all) {
    const own = (el.innerText || el.textContent || '').trim();
    if (!own || !own.includes(needle)) continue;
    if (el.querySelector(interactive)) continue;
    best = el;
    break;
  }
  if (!best) return null;
  const target = best.closest(interactive);
  return target || best;
})()`, jsString(needle))
	return s.evalObject(ctx, expr)
}

// ClickTarget clicks one addressed element.
func (s *Session) ClickTarget(ctx context.Context, t Target) error {
	tr, err := s.resolve(ctx, t)
	if err != nil {
		return s.withDiagnostics(err)
	}
	return s.withDiagnostics(s.clickResolved(ctx, tr))
}

const jsClick = `function(){ /*forge:click*/
  if (this.disabled) return 'forge:disabled';
  if (this.scrollIntoView) this.scrollIntoView({block: 'center', inline: 'center'});
  this.click();
  return 'OK';
}`

func (s *Session) clickResolved(ctx context.Context, tr *targetRef) error {
	out, err := s.callOnString(ctx, tr.objectID, jsClick)
	if err != nil {
		return err
	}
	switch out {
	case "OK":
		return nil
	case "forge:disabled":
		return fmt.Errorf("元素已禁用：%s", tr.label)
	default:
		return fmt.Errorf("点击失败：%s", out)
	}
}

const jsFill = `function(text){ /*forge:fill*/
  this.focus();
  if (this.isContentEditable) {
    this.textContent = text;
  } else if ('value' in this) {
    const proto = Object.getPrototypeOf(this);
    const desc = Object.getOwnPropertyDescriptor(proto, 'value');
    if (desc && desc.set) { desc.set.call(this, text); } else { this.value = text; }
  } else {
    return 'forge:not-editable';
  }
  this.dispatchEvent(new Event('input', {bubbles: true}));
  this.dispatchEvent(new Event('change', {bubbles: true}));
  return 'OK';
}`

// FillTarget sets an input/textarea/contenteditable value and fires input and
// change events. The bool result reports whether the target is a password
// field: callers must keep that value out of their output and logs.
func (s *Session) FillTarget(ctx context.Context, t Target, text string, submit bool) (bool, error) {
	tr, err := s.resolve(ctx, t)
	if err != nil {
		return false, s.withDiagnostics(err)
	}
	out, err := s.callOnString(ctx, tr.objectID, jsFill, text)
	if err != nil {
		return tr.sensitive, s.withDiagnostics(err)
	}
	if out != "OK" {
		return tr.sensitive, s.withDiagnostics(fmt.Errorf("输入失败：%s", out))
	}
	if submit {
		if _, err := s.callOnString(ctx, tr.objectID, jsSubmit); err != nil {
			return tr.sensitive, s.withDiagnostics(err)
		}
	}
	return tr.sensitive, nil
}

const jsSubmit = `function(){ /*forge:submit*/
  const f = this.form;
  if (!f) return 'NO_FORM';
  if (f.requestSubmit) { f.requestSubmit(); } else { f.submit(); }
  return 'OK';
}`

const jsExtract = `function(){ /*forge:extract*/
  if (this.type && String(this.type).toLowerCase() === 'password') return '[REDACTED]';
  const tag = (this.tagName || '').toUpperCase();
  if (tag === 'SELECT') {
    return Array.from(this.selectedOptions || []).map(o => (o.textContent || '').trim()).join(', ');
  }
  if (tag === 'INPUT' || tag === 'TEXTAREA') {
    return String(this.value == null ? '' : this.value);
  }
  return (this.innerText || this.textContent || '').trim();
}`

// ExtractTarget reads text/value from one addressed element. Password fields
// always yield Redacted.
func (s *Session) ExtractTarget(ctx context.Context, t Target) (string, error) {
	if strings.TrimSpace(t.Ref) == "" && strings.TrimSpace(t.Selector) == "" &&
		strings.TrimSpace(t.Role) == "" && strings.TrimSpace(t.Name) == "" && strings.TrimSpace(t.Text) != "" {
		out, err := s.extractByText(ctx, strings.TrimSpace(t.Text))
		return out, s.withDiagnostics(err)
	}
	tr, err := s.resolve(ctx, t)
	if err != nil {
		return "", s.withDiagnostics(err)
	}
	if tr.sensitive {
		return Redacted, nil
	}
	out, err := s.callOnString(ctx, tr.objectID, jsExtract)
	return out, s.withDiagnostics(err)
}

// extractByText returns the visible text of the deepest element containing
// needle. Input values (including passwords) are not part of innerText, so this
// path cannot leak a typed password.
func (s *Session) extractByText(ctx context.Context, needle string) (string, error) {
	expr := fmt.Sprintf(`(() => { /*forge:eval:text-extract*/
  const needle = %s;
  const all = Array.from(document.querySelectorAll('body *'));
  let best = '';
  for (const el of all) {
    const own = (el.innerText || el.textContent || '').trim();
    if (own && own.includes(needle) && own.length > best.length) best = own;
  }
  return best;
})()`, jsString(needle))
	return s.Evaluate(ctx, expr)
}

// ---- CDP helpers ----

func jsString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

type cdpResult struct {
	Result struct {
		Type     string          `json:"type"`
		Subtype  string          `json:"subtype"`
		Value    json.RawMessage `json:"value"`
		ObjectID string          `json:"objectId"`
	} `json:"result"`
	ExceptionDetails *struct {
		Text      string `json:"text"`
		Exception *struct {
			Description string `json:"description"`
		} `json:"exception"`
	} `json:"exceptionDetails"`
}

func decodeCDPResult(res json.RawMessage) (*cdpResult, error) {
	var out cdpResult
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	if ed := out.ExceptionDetails; ed != nil {
		msg := strings.TrimSpace(ed.Text)
		if ed.Exception != nil && strings.TrimSpace(ed.Exception.Description) != "" {
			msg = strings.TrimSpace(ed.Exception.Description)
		}
		if msg == "" {
			msg = "未知脚本错误"
		}
		return nil, fmt.Errorf("页面脚本出错：%s", msg)
	}
	return &out, nil
}

// evalObject evaluates expression and returns a remote object id, or "" when
// the expression produced null/undefined.
func (s *Session) evalObject(ctx context.Context, expression string) (string, error) {
	res, err := s.cdp.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expression,
		"returnByValue": false,
		"awaitPromise":  true,
	})
	if err != nil {
		return "", err
	}
	out, err := decodeCDPResult(res)
	if err != nil {
		return "", err
	}
	if out.Result.Subtype == "null" {
		return "", nil
	}
	return out.Result.ObjectID, nil
}

func (s *Session) callFunction(ctx context.Context, objectID, fn string, args ...any) (json.RawMessage, error) {
	cdpArgs := make([]any, 0, len(args))
	for _, a := range args {
		cdpArgs = append(cdpArgs, map[string]any{"value": a})
	}
	res, err := s.cdp.call(ctx, "Runtime.callFunctionOn", map[string]any{
		"objectId":            objectID,
		"functionDeclaration": fn,
		"arguments":           cdpArgs,
		"returnByValue":       true,
		"awaitPromise":        false,
	})
	if err != nil {
		return nil, err
	}
	out, err := decodeCDPResult(res)
	if err != nil {
		return nil, err
	}
	return out.Result.Value, nil
}

func (s *Session) callOnString(ctx context.Context, objectID, fn string, args ...any) (string, error) {
	raw, err := s.callFunction(ctx, objectID, fn, args...)
	if err != nil {
		return "", err
	}
	var str string
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	if err := json.Unmarshal(raw, &str); err != nil {
		return string(raw), nil
	}
	return str, nil
}
