package lsp

import (
	"testing"
)

func TestBuiltinClangdAndJdtls(t *testing.T) {
	if spec, ok := SpecFor("a.c"); !ok || spec.Command != "clangd" || len(spec.Args) == 0 || spec.LanguageID != "c" {
		t.Fatalf("SpecFor(a.c) = %+v ok=%v, want clangd/c", spec, ok)
	}
	for _, file := range []string{"a.h", "a.cpp", "a.hpp", "a.cc"} {
		spec, ok := SpecFor(file)
		if !ok || spec.Command != "clangd" || len(spec.Args) == 0 || spec.LanguageID != "cpp" {
			t.Fatalf("SpecFor(%s) = %+v ok=%v, want clangd/cpp", file, spec, ok)
		}
	}
	spec, ok := SpecFor("Main.java")
	if !ok || spec.Command != "jdtls" || spec.LanguageID != "java" {
		t.Fatalf("SpecFor(java) = %+v ok=%v, want jdtls", spec, ok)
	}
	exts := SupportedExtensions()
	hasC, hasJava := false, false
	for _, e := range exts {
		if e == ".c" {
			hasC = true
		}
		if e == ".java" {
			hasJava = true
		}
	}
	if !hasC || !hasJava {
		t.Fatalf("SupportedExtensions missing C/Java: %v", exts)
	}
}

func TestCustomServerRegistryFromJSONAndEnv(t *testing.T) {
	defer ResetCustomServers()
	if err := LoadCustomServersJSON([]byte(`[{"command":"my-lsp","args":["--stdio"],"languageId":"foo","extensions":[".foo","bar"]}]`)); err != nil {
		t.Fatal(err)
	}
	spec, ok := SpecFor("x.foo")
	if !ok || spec.Command != "my-lsp" || spec.LanguageID != "foo" {
		t.Fatalf("custom .foo = %+v ok=%v", spec, ok)
	}
	if spec2, ok := SpecFor("x.bar"); !ok || spec2.Command != "my-lsp" {
		t.Fatalf("custom bar = %+v ok=%v", spec2, ok)
	}
	// Builtin extensions stay intact.
	if g, ok := SpecFor("main.go"); !ok || g.Command != "gopls" {
		t.Fatalf("builtin go spec lost: %+v", g)
	}

	ResetCustomServers()
	t.Setenv("FORGE_LSP_SERVERS", `{"servers":[{"command":"env-lsp","args":["--stdio"],"languageId":"baz","extensions":[".baz"]}]}`)
	defer ResetCustomServers()
	spec, ok = SpecFor("x.baz")
	if !ok || spec.Command != "env-lsp" || spec.LanguageID != "baz" {
		t.Fatalf("env custom .baz = %+v ok=%v", spec, ok)
	}
	t.Setenv("FORGE_LSP_SERVERS", "")
	if _, ok := SpecFor("x.baz"); ok {
		t.Fatal("cleared env custom extension should no longer resolve")
	}
}
