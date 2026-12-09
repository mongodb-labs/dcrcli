package collectorconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Provisioning the policy directory opts an installation into managed mode.
// A missing file inside that directory must prevent collection.
func RequiredLogRedaction() (bool, error) {
	dir, err := logPolicyDirectory()
	if err != nil {
		return false, err
	}
	return readLogPolicy(dir)
}

func readLogPolicy(dir string) (bool, error) {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	path := filepath.Join(dir, "policy.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	// Read exactly one property. In particular, reject duplicate settings.
	dec := json.NewDecoder(bytes.NewReader(b))
	want := func(token json.Token) bool { v, e := dec.Token(); return e == nil && v == token }
	invalid := fmt.Errorf("expected a single require_log_redaction boolean in %s", path)
	if !want(json.Delim('{')) || !want("require_log_redaction") {
		return false, invalid
	}
	v, err := dec.Token()
	required, ok := v.(bool)
	if err != nil || !ok || !want(json.Delim('}')) {
		return false, invalid
	}
	if _, err = dec.Token(); err != io.EOF {
		return false, invalid
	}
	return required, nil
}

func ResolveLogRedaction(logs, required bool, choice *bool) (bool, error) {
	if !logs {
		return false, nil
	}
	if required && choice != nil && !*choice {
		return false, errors.New("administrator policy requires MongoDB log redaction")
	}
	return required || choice != nil && *choice, nil
}
