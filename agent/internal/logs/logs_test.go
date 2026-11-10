package logs

import "testing"

func TestSplitTimestamp(t *testing.T) {
	cases := []struct{ line, ts, text string }{
		{"2026-11-10T11:13:02.123456789Z {\"level\":\"info\"}", "2026-11-10T11:13:02.123456789Z", "{\"level\":\"info\"}"},
		{"2026-11-10T11:13:02Z ", "2026-11-10T11:13:02Z", ""},
		{"plain line without a timestamp", "", "plain line without a timestamp"},
		{"", "", ""},
	}
	for _, c := range cases {
		ts, text := splitTimestamp(c.line)
		if ts != c.ts || text != c.text {
			t.Errorf("splitTimestamp(%q) = %q, %q; want %q, %q", c.line, ts, text, c.ts, c.text)
		}
	}
}
