//go:build !windows

package logredact

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteArchive(t *testing.T) {
	bin, src := t.TempDir(), t.TempDir()
	// Shell punctuation in the source path must be treated as data.
	path := filepath.Join(src, "private ' $(false); name.log")
	put(t, path, []byte(original))
	put(t, path+".1.gz", compressed(t, original))
	ssh := filepath.Join(bin, "ssh")
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	remote := &Remote{User: "support", Host: "db.example"}
	run := func(script, out string) error {
		t.Helper()
		if err := os.WriteFile(ssh, []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
		return Archive(context.Background(), path, out, remote)
	}
	const fixture = `[ "$*" = "-T -l support -- db.example bash -s" ] || exit 2
exec bash -s`
	out := t.TempDir()
	if err := run(fixture, out); err != nil {
		t.Fatal(err)
	}
	files := unpack(t, out)
	for _, n := range []string{"log-0001.log", "log-0002.log"} {
		if files[n] != expected+"\n" {
			t.Errorf("unexpected redaction for %s", n)
		}
	}
	put(t, path, []byte("\n \t\r\n"+strings.Repeat("x", maxLine+300)+"\n"+marker+"\n"+original))
	damaged := compressed(t, original)
	put(t, path+".2.gz", damaged[:len(damaged)-4])
	var wire bytes.Buffer
	if err := remote.stream(context.Background(), path, &wire); err != nil || strings.Contains(wire.String(), marker) {
		t.Fatal("SSH stream failed or contained unredacted input", err)
	}
	out = t.TempDir()
	if err := run(fixture, out); !errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	files = unpack(t, out)
	var counts summary
	if err := json.Unmarshal([]byte(files["summary.json"]), &counts); err != nil {
		t.Fatal(err)
	}
	if counts != (summary{Version: 3, Files: 3, Records: 2, Discarded: 1, omissions: omissions{Malformed: 1, Oversized: 1}}) {
		t.Fatal(counts)
	}
	// Exercise the fixed script itself with no jq on the remote PATH.
	for _, script := range []string{`PATH=/dev/null exec /bin/bash -s`, "echo " + marker + " >&2; exit 1", "echo " + marker, "bash -s; exit 1"} {
		out = t.TempDir()
		err := run(script, out)
		if err == nil || strings.Contains(err.Error(), marker) {
			t.Fatal("expected safe remote failure")
		}
		if strings.Contains(script, "PATH=") && !strings.Contains(err.Error(), "jq") {
			t.Fatal(err)
		}
		list, err := os.ReadDir(out)
		if err != nil || len(list) != 0 {
			t.Fatal(list, err)
		}
	}
}
