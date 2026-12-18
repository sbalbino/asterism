package web

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain makes the test binary a fake agent when WEB_FAKE=1: the profile of
// the tests names os.Args[0] as the command of the evaluator and of the
// execution, so no test ever runs the real `claude`. The fake reads stdin to
// tell the evaluator (its prompt has "asterism-eval") from the execution and
// answers by environment:
//
//	WEB_FAKE_LOG        file where it appends "eval" or "run" for each call
//	WEB_FAKE_VERDICT    the JSON of the evaluator (default: seguro)
//	WEB_FAKE_NEED_INPUT "1": the execution asks for more context
//	WEB_FAKE_ANSWER     the text of the execution (default: fake-answer)
//	WEB_FAKE_SLEEP_MS   the execution waits that long before answering
func TestMain(m *testing.M) {
	if os.Getenv("WEB_FAKE") == "1" {
		in, _ := io.ReadAll(os.Stdin)
		eval := strings.Contains(string(in), "asterism-eval")
		if f := os.Getenv("WEB_FAKE_LOG"); f != "" {
			if fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				what := "run"
				if eval {
					what = "eval"
				}
				fmt.Fprintln(fh, what)
				fh.Close()
			}
		}
		switch {
		case eval:
			v := os.Getenv("WEB_FAKE_VERDICT")
			if v == "" {
				v = `{"verdict":"seguro","reasons":["ok"]}`
			}
			fmt.Print(v)
		default:
			if ms, _ := strconv.Atoi(os.Getenv("WEB_FAKE_SLEEP_MS")); ms > 0 {
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
			switch {
			case os.Getenv("WEB_FAKE_NEED_INPUT") == "1":
				fmt.Print("ASTERISM-NEED-INPUT\nqual branch?")
			case os.Getenv("WEB_FAKE_ANSWER") != "":
				fmt.Print(os.Getenv("WEB_FAKE_ANSWER"))
			default:
				fmt.Print("fake-answer")
			}
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
