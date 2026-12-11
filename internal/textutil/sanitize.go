package textutil

import "regexp"

// fmtBadVerb matches Go's fmt error markers such as %!w(<nil>) or %!s(int=3)
// that leak into user-facing text when an upstream library formats a nil or
// mistyped argument.
var fmtBadVerb = regexp.MustCompile(`%![a-zA-Z]\(<nil>\)`)

// SanitizeFmtArtifacts removes fmt's %!verb(...) diagnostics from a message.
// Synth v8.0 wraps a nil context error with %w on HITL timeouts, which would
// otherwise surface as "timed out ...: %!w(<nil>)". We cannot patch the module,
// so every user-visible error passes through here instead.
func SanitizeFmtArtifacts(s string) string {
	if s == "" || !containsBadVerb(s) {
		return s
	}
	return fmtBadVerb.ReplaceAllString(s, "nil")
}

func containsBadVerb(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '%' && s[i+1] == '!' {
			return true
		}
	}
	return false
}

// SanitizeErrorText is SanitizeFmtArtifacts for error values, preserving nil.
func SanitizeErrorText(err error) string {
	if err == nil {
		return ""
	}
	return SanitizeFmtArtifacts(err.Error())
}
