package textutil

import "testing"

func TestSanitizeFmtArtifacts(t *testing.T) {
	cases := map[string]string{
		"timed out waiting for human response: %!w(<nil>)": "timed out waiting for human response: nil",
		"tool failed: %!w(<nil>) (code 3)":                 "tool failed: nil (code 3)",
		"%!s(<nil>) %!d(int=2)":                            "nil %!d(int=2)",
		"normal message":                                   "normal message",
		"":                                                 "",
	}
	for in, want := range cases {
		if got := SanitizeFmtArtifacts(in); got != want {
			t.Errorf("SanitizeFmtArtifacts(%q) = %q, want %q", in, got, want)
		}
	}
	if SanitizeErrorText(nil) != "" {
		t.Fatal("nil error should stay empty")
	}
	if got := SanitizeErrorText(errString("%!w(<nil>)")); got != "nil" {
		t.Fatalf("error text = %q", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
