package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// parseInterleaved parses flags that may come before, between or after the
// positional arguments (the flag package stops at the first positional one,
// and agents write "show th_x --json").
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("asterism "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// isSet reports whether flag name was given on the command line.
func isSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func splitList(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func wantArgs(pos []string, usage string, n int) error {
	if len(pos) != n {
		return fmt.Errorf("usage: asterism %s", usage)
	}
	return nil
}

// readBody returns --body, or the contents of --body-file ("-" is stdin).
func (e *env) readBody(body, file string, bodySet, fileSet bool) (string, error) {
	switch {
	case bodySet && fileSet:
		return "", fmt.Errorf("use --body or --body-file, not both")
	case bodySet:
		return body, nil
	case fileSet:
		var r io.Reader = e.stdin
		if file != "-" {
			f, err := os.Open(file)
			if err != nil {
				return "", err
			}
			defer f.Close()
			r = f
		}
		b, err := io.ReadAll(io.LimitReader(r, 4<<20))
		return string(b), err
	}
	return "", nil
}

func parseTTL(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid --ttl %q (example: 2h)", s)
	}
	return d, nil
}
