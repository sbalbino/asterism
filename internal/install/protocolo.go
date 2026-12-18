package install

import "strings"

// ProtocolCommand is the command that Windows runs for a URI "asterism:thread/ID"
// (the toast click): `asterism protocol "%1"`, with the extra arguments
// (--home DIR, the install's own) before `protocol`. Windows hands %1 over as
// typed, and any web page can ask it to open asterism:, so the URI must never
// be read as options: `protocol` takes exactly one argument, the URI, and
// checks it (scheme without regard to case, id [a-z0-9_]{1,80}); a quote in
// the URI that makes more arguments is a refusal. The home is never taken from it.
func ProtocolCommand(bin string, extraArgs []string) string {
	parts := []string{quoteWin(bin)}
	for _, a := range extraArgs {
		parts = append(parts, quoteWin(a))
	}
	parts = append(parts, "protocol", `"%1"`)
	return strings.Join(parts, " ")
}

// quoteWin quotes one argument for the Windows command line, by the rules of
// CommandLineToArgvW (the same as syscall.EscapeArg, which only exists on Windows).
func quoteWin(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes+1)) // the slashes before a quote are doubled, and the quote escaped
			slashes = 0
		default:
			slashes = 0
		}
		b.WriteByte(c)
	}
	b.WriteString(strings.Repeat(`\`, slashes)) // before the closing quote
	b.WriteByte('"')
	return b.String()
}
