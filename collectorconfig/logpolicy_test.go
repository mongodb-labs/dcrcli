package collectorconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSystemLogPolicy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "managed")
	if required, err := readLogPolicy(dir); err != nil || required {
		t.Fatal(required, err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readLogPolicy(dir); err == nil {
		t.Fatal("missing managed policy accepted")
	}
	for _, s := range []string{`{}`, `{"require_log_redaction":null}`, `{"require_log_redaction":true,"require_log_redaction":false}`, `{"require_log_redaction":false} {}`, `{"require_log_redaction":true}`, `{"require_log_redaction":false}`} {
		if err := os.WriteFile(filepath.Join(dir, "policy.json"), []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
		required, err := readLogPolicy(dir)
		if (err == nil) != (s == `{"require_log_redaction":true}` || s == `{"require_log_redaction":false}`) || required != (s == `{"require_log_redaction":true}`) {
			t.Fatal(s, required, err)
		}
	}
}

func TestRedactionChoice(t *testing.T) {
	yes, no := true, false
	for _, required := range []bool{false, true} {
		for _, logs := range []bool{false, true} {
			for _, choice := range []*bool{nil, &yes, &no} {
				got, err := ResolveLogRedaction(logs, required, choice)
				reject := logs && required && choice == &no
				if (err != nil) != reject || got != (logs && !reject && (required || choice == &yes)) {
					t.Fatal(logs, required, choice, got, err)
				}
			}
		}
	}
}

func TestRunConfigLogRedaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := GenerateSample(path); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil || c.RedactLogs != nil {
		t.Fatal(c, err)
	}
	for _, value := range []string{"true", "false"} {
		if err := os.WriteFile(path, []byte(`{"redact_logs":`+value+`}`), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if err != nil || c.RedactLogs == nil || *c.RedactLogs != (value == "true") {
			t.Fatal(c, err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"require_log_redaction":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("misplaced system policy silently accepted")
	}
}
