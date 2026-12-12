package browser

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func fakeSession(f *fakeCDP) *Session {
	return &Session{cdp: f, hostCache: map[string]bool{}}
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func findElement(t *testing.T, elements []Element, pred func(Element) bool) Element {
	t.Helper()
	for _, e := range elements {
		if pred(e) {
			return e
		}
	}
	t.Fatalf("element not found in %+v", elements)
	return Element{}
}

func TestObserveAssignsStableRefs(t *testing.T) {
	button := &fakeNode{Backend: 1, Tag: "button", Name: "Submit", Attrs: map[string]string{"id": "submit"}}
	link := &fakeNode{Backend: 2, Tag: "a", Name: "Docs", Attrs: map[string]string{"href": "/docs"}}
	email := &fakeNode{Backend: 3, Tag: "input", Name: "Email", Type: "email"}
	password := &fakeNode{Backend: 4, Tag: "input", Name: "Password", Password: true, Value: "s3cret"}
	checkbox := &fakeNode{Backend: 5, Tag: "input", Name: "Remember", Type: "checkbox", Checked: true}
	// Excluded: non-interactive and password-bearing text never appears.
	f := newFakeCDP(button, link, email, password, checkbox,
		&fakeNode{Backend: 6, Tag: "div", Role: "paragraph", Text: "Read the manual"})
	s := fakeSession(f)

	first, err := s.Observe(testCtx(t))
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if len(first) != 5 {
		t.Fatalf("Observe returned %d elements, want 5: %+v", len(first), first)
	}
	wantRefs := []string{"@e1", "@e2", "@e3", "@e4", "@e5"}
	for i, e := range first {
		if e.Ref != wantRefs[i] {
			t.Fatalf("element %d ref = %q, want %q", i, e.Ref, wantRefs[i])
		}
	}
	pw := findElement(t, first, func(e Element) bool { return e.Sensitive })
	if pw.Value != Redacted || pw.Type != "password" || pw.Name != "Password" {
		t.Fatalf("password element = %+v, want redacted marker", pw)
	}
	if strings.Contains(fmt.Sprint(first), "s3cret") {
		t.Fatal("observe leaked a password value")
	}
	linkEl := findElement(t, first, func(e Element) bool { return e.Role == "link" })
	if linkEl.Href != "/docs" || linkEl.Tag != "a" {
		t.Fatalf("link element = %+v", linkEl)
	}
	checkboxEl := findElement(t, first, func(e Element) bool { return e.Role == "checkbox" })
	if checkboxEl.Checked == nil || !*checkboxEl.Checked {
		t.Fatalf("checkbox element = %+v, want checked", checkboxEl)
	}

	second, err := s.Observe(testCtx(t))
	if err != nil {
		t.Fatalf("Observe again: %v", err)
	}
	for i := range first {
		if first[i].Ref != second[i].Ref || first[i].Name != second[i].Name {
			t.Fatalf("refs not stable: first=%+v second=%+v", first[i], second[i])
		}
	}

	// A new element gets a fresh ref; existing refs keep their numbers.
	f.setNodes(button, link, email, password, checkbox,
		&fakeNode{Backend: 7, Tag: "button", Name: "Cancel"})
	third, err := s.Observe(testCtx(t))
	if err != nil {
		t.Fatalf("Observe with new node: %v", err)
	}
	for i, e := range third[:5] {
		if e.Ref != wantRefs[i] {
			t.Fatalf("existing ref %d changed to %q", i, e.Ref)
		}
	}
	if third[5].Ref != "@e6" || third[5].Name != "Cancel" {
		t.Fatalf("new element = %+v, want @e6 Cancel", third[5])
	}
}

func TestObserveNavigationInvalidatesRefs(t *testing.T) {
	f := newFakeCDP(&fakeNode{Backend: 1, Tag: "button", Name: "Submit"})
	s := fakeSession(f)
	ctx := testCtx(t)

	elements, err := s.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	oldRef := elements[0].Ref
	if oldRef != "@e1" {
		t.Fatalf("ref = %q, want @e1", oldRef)
	}
	if err := s.Navigate(ctx, "https://1.1.1.1/"); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	if err := s.ClickTarget(ctx, Target{Ref: oldRef}); err == nil || !strings.Contains(err.Error(), "已失效") {
		t.Fatalf("stale ref click error = %v, want invalidation", err)
	}

	f.setNodes(&fakeNode{Backend: 20, Tag: "button", Name: "Next"})
	after, err := s.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe after navigation: %v", err)
	}
	if len(after) != 1 || after[0].Ref != "@e1" || after[0].Name != "Next" {
		t.Fatalf("refs after navigation = %+v, want one @e1 Next", after)
	}
	if err := s.ClickTarget(ctx, Target{Ref: "@e1"}); err != nil {
		t.Fatalf("click fresh ref: %v", err)
	}
	if !f.nodes[0].Clicked {
		t.Fatal("fresh ref click did not reach the page")
	}
}

func TestClickTargetRefRoleNameAndText(t *testing.T) {
	button := &fakeNode{Backend: 1, Tag: "button", Name: "Submit", Attrs: map[string]string{"id": "submit"}}
	link := &fakeNode{Backend: 2, Tag: "a", Name: "Learn more", Attrs: map[string]string{"href": "/learn"}}
	manual := &fakeNode{Backend: 3, Tag: "div", Role: "paragraph", Text: "Read the manual"}
	f := newFakeCDP(button, link, manual)
	s := fakeSession(f)
	ctx := testCtx(t)

	elements, err := s.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	linkRef := findElement(t, elements, func(e Element) bool { return e.Role == "link" }).Ref

	if err := s.ClickTarget(ctx, Target{Ref: linkRef}); err != nil {
		t.Fatalf("click by ref: %v", err)
	}
	if !link.Clicked {
		t.Fatal("click by ref did not reach the element")
	}
	if err := s.ClickTarget(ctx, Target{Role: "button", Name: "Sub"}); err != nil {
		t.Fatalf("click by role+name: %v", err)
	}
	if !button.Clicked {
		t.Fatal("click by role+name did not reach the button")
	}
	if err := s.ClickTarget(ctx, Target{Selector: "#submit"}); err != nil {
		t.Fatalf("click by selector: %v", err)
	}
	// Paragraph nodes are not interactives, so this exercises the text fallback.
	if err := s.ClickTarget(ctx, Target{Text: "Read the manual"}); err != nil {
		t.Fatalf("click by text: %v", err)
	}
	if !manual.Clicked {
		t.Fatal("click by text did not reach the paragraph element")
	}
	if err := s.ClickTarget(ctx, Target{Ref: "@e99"}); err == nil {
		t.Fatal("unknown ref should fail")
	}
	if err := s.ClickTarget(ctx, Target{Role: "button", Name: "Missing"}); err == nil {
		t.Fatal("missing role+name should fail")
	}
}

func TestFillAndExtractRedactPasswords(t *testing.T) {
	password := &fakeNode{Backend: 1, Tag: "input", Name: "Password", Password: true, Attrs: map[string]string{"id": "pw"}}
	email := &fakeNode{Backend: 2, Tag: "input", Name: "Email", Type: "email"}
	f := newFakeCDP(password, email)
	s := fakeSession(f)
	ctx := testCtx(t)

	elements, err := s.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	pwRef := findElement(t, elements, func(e Element) bool { return e.Sensitive }).Ref
	emailRef := findElement(t, elements, func(e Element) bool { return e.Type == "email" }).Ref

	sensitive, err := s.FillTarget(ctx, Target{Ref: pwRef}, "hunter2", false)
	if err != nil {
		t.Fatalf("fill password: %v", err)
	}
	if !sensitive {
		t.Fatal("fill on a password field must report sensitive")
	}
	if password.Value != "hunter2" || password.FillCount != 1 {
		t.Fatalf("fake element = %+v, want the fill applied", password)
	}
	got, err := s.ExtractTarget(ctx, Target{Ref: pwRef})
	if err != nil {
		t.Fatalf("extract password: %v", err)
	}
	if got != Redacted {
		t.Fatalf("extract password = %q, want %q", got, Redacted)
	}
	bySelector, err := s.ExtractTarget(ctx, Target{Selector: "#pw"})
	if err != nil || bySelector != Redacted {
		t.Fatalf("selector extract = %q err=%v, want redacted", bySelector, err)
	}

	sensitive, err = s.FillTarget(ctx, Target{Ref: emailRef}, "a@b.c", false)
	if err != nil || sensitive {
		t.Fatalf("fill email: sensitive=%v err=%v", sensitive, err)
	}
	got, err = s.ExtractTarget(ctx, Target{Ref: emailRef})
	if err != nil || got != "a@b.c" {
		t.Fatalf("extract email = %q, err=%v", got, err)
	}

	after, err := s.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe after fill: %v", err)
	}
	if strings.Contains(fmt.Sprint(after), "hunter2") {
		t.Fatal("observe leaked the filled password")
	}
}
