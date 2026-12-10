package logredact

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const marker = "synthetic-private-value"
const original = `{"t":{"$date":"2026-01-03T11:00:00+01:00"},"s":"I","c":"COMMAND","id":51803,"ctx":"synthetic-private-value","msg":"synthetic-private-value","attr":{"command":{"filter":{"patient@example.com":"synthetic-private-value"}}},"truncated":{"patient@example.com":1},"unknown":"synthetic-private-value"}`
const expected = `{"t":{"$date":"2026-01-03T11:00:00+01:00"},"s":"I","c":"COMMAND","id":51803,"ctx":"###","msg":"###","attr":{"command":{"filter":{"patient@example.com":"###"}}},"truncated":{"patient@example.com":"###"},"unknown":"###"}`

func put(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func compressed(t *testing.T, data string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Name = marker
	if _, err := io.WriteString(w, data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func unpack(t *testing.T, dir string) map[string]string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil || len(list) != 1 || list[0].Name() != "logarchive.redacted.tar.gz" {
		t.Fatalf("unexpected output %v (%v)", list, err)
	}
	f, err := os.Open(filepath.Join(dir, list[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	result := map[string]string{}
	tr := tar.NewReader(gz)
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(tr)
		if e != nil {
			t.Fatal(e)
		}
		result[h.Name] = string(b)
	}
	return result
}

func TestArchiveRedactionAndOmissions(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, marker+".log")
	source := "\n \t\r\n" + marker + "\n" + strings.Repeat("x", maxLine+3) + "\n" + original + "\n"
	put(t, path, []byte(source))
	put(t, path+".1.gz", compressed(t, original))
	corrupt := compressed(t, original+"\n")
	corrupt[len(corrupt)-5] ^= 0xff
	put(t, path+".2.gz", corrupt)
	put(t, path+".backup", []byte(original))

	var wire bytes.Buffer
	if err := stream(context.Background(), path, &wire); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.String(), marker) {
		t.Fatal("jq output exposed marker")
	}
	if err := Archive(context.Background(), path, out, nil); !errors.Is(err, ErrPartial) {
		t.Fatal(err)
	}
	files := unpack(t, out)
	if len(files) != 3 || files["log-0001.log"] != "\n\n"+expected+"\n" || files["log-0002.log"] != expected+"\n" {
		t.Fatal("unexpected archive members or schema")
	}
	var counts summary
	if err := json.Unmarshal([]byte(files["summary.json"]), &counts); err != nil {
		t.Fatal(err)
	}
	if counts != (summary{Version: 3, Files: 3, Records: 2, Discarded: 1, omissions: omissions{Malformed: 1, Oversized: 1}}) {
		t.Fatal(counts)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != source {
		t.Fatal("source changed")
	}
}

func TestArchiveFailuresDoNotPublish(t *testing.T) {
	path := filepath.Join(t.TempDir(), marker)
	out := t.TempDir()
	for _, input := range []string{"", marker, strings.Replace(original, `"COMMAND"`, "false", 1), strings.Replace(original, "51803", "null", 1)} {
		put(t, path, []byte(input))
		err := Archive(context.Background(), path, out, nil)
		if err == nil || strings.Contains(err.Error(), marker) {
			t.Fatal("expected safe error")
		}
		if entries, e := os.ReadDir(out); e != nil || len(entries) != 0 {
			t.Fatal(entries, e)
		}
	}
	put(t, path, []byte(original))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Archive(ctx, path, out, nil); err == nil {
		t.Fatal("published canceled archive")
	}
	if err := Archive(context.Background(), path, out, nil); err != nil {
		t.Fatal(err)
	}
	if unpack(t, out)["log-0001.log"] != expected+"\n" {
		t.Fatal("missing record")
	}
}

func TestRejectUnexpectedSourceOutput(t *testing.T) {
	for _, wire := range []string{"banner", protocol + "\nfile\n" + original + "\nend 0\ndone\n", protocol + "\nfile\n" + expected + "\n", protocol + "\ndone\n" + marker} {
		dir := t.TempDir()
		tw := tar.NewWriter(io.Discard)
		if err := consume(strings.NewReader(wire), tw, dir, &summary{}); !errors.Is(err, errProtocol) {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
	}
}

func TestFailedPublicationRemovesTemporaryFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(t.TempDir(), "mongod.log")
	put(t, path, []byte(original))
	// A directory at the destination prevents the final atomic rename.
	dest := filepath.Join(dir, "logarchive.redacted.tar.gz")
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := Archive(context.Background(), path, dir, nil); err == nil {
		t.Fatal("expected publication error")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatal("incomplete archive left behind", entries, err)
	}
}

func TestMongoDBLogComponentNames(t *testing.T) {
	for _, component := range []string{"-", "CONNPOOL", "SH_REFR", "TXN", "RDELETER", "WTTXN"} {
		line := strings.Replace(expected, "COMMAND", component, 1)
		if _, err := validatedRecord([]byte(line)); err != nil {
			t.Fatalf("component %s: %v", component, err)
		}
	}
}

func TestPIIMaskingPolicy(t *testing.T) {
	const slow = `{"t":{"$date":"2026-12-09T10:15:30.000Z"},"s":"I","c":"COMMAND","id":51803,"msg":"Slow query","attr":{"ns":"clinic.patients","command":{"find":"patients","filter":{"email":"jo@example.com","dateOfBirth":"1987-04-12","patientId":91742},"$db":"clinic"},"remote":"192.0.2.24:53190","docsExamined":18402,"nreturned":1,"durationMillis":287}}`
	const masked = `{"t":{"$date":"2026-12-09T10:15:30.000Z"},"s":"I","c":"COMMAND","id":51803,"msg":"Slow query","attr":{"ns":"###","command":{"find":"###","filter":{"email":"###","dateOfBirth":"###","patientId":"###"},"$db":"###"},"remote":"###","docsExamined":18402,"nreturned":1,"durationMillis":287}}`
	cases := []struct{ name, input, output string }{
		{"slow query", slow, masked},
		{"free message", strings.Replace(slow, "Slow query", "patient: jo@example.com", 1), "###"},
		{"wrong event", strings.Replace(slow, "51803", "42", 1), "###"},
		{"unknown nested key", strings.Replace(slow, `"patientId":91742`, `"patientId":{"key@example.org":91742}`, 1), `"patientId":{"key@example.org":"###"}`},
		{"unknown attribute", strings.Replace(slow, `"ns":`, `"key@example.org":"patient","ns":`, 1), `"key@example.org":"###"`},
		{"wrong metric type", strings.Replace(slow, `"durationMillis":287`, `"durationMillis":"jo@example.com"`, 1), `"durationMillis":"###"`},
		{"array key", strings.Replace(slow, `"patientId":91742`, `"$and":[{"key@example.org":123}]`, 1), `"$and":[{"key@example.org":"###"}]`},
		{"unknown command key", strings.Replace(slow, `"find":`, `"key@example.org":123,"find":`, 1), `"key@example.org":"###","find":"###"`},
		{"inserted document", strings.Replace(slow, `"filter":`, `"documents":[{"email":"jo@example.com"}],"filter":`, 1), `"documents":[{"email":"###"}]`},
		{"sensitive document key", strings.Replace(slow, `"filter":`, `"documents":[{"key@example.org":"patient"}],"filter":`, 1), `"documents":[{"key@example.org":"###"}]`},
		{"query operators", strings.Replace(slow, `"patientId":91742`, `"$and":[{"patientId":{"$in":[91742,91742]}}]`, 1), `"$and":[{"patientId":{"$in":["###","###"]}}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "mongod.log")
			put(t, path, []byte(tc.input))
			out := t.TempDir()
			if err := Archive(context.Background(), path, out, nil); err != nil {
				t.Fatal(err)
			}
			line := strings.TrimSpace(unpack(t, out)["log-0001.log"])
			if !strings.Contains(line, tc.output) || strings.Contains(line, "jo@example.com") || strings.Contains(line, "91742") {
				t.Fatalf("unexpected sanitized record for %s", tc.name)
			}
			if tc.name == "free message" || tc.name == "wrong event" {
				if !strings.Contains(line, `"msg":"###"`) || !strings.Contains(line, `"docsExamined":"###"`) {
					t.Fatal("unapproved event kept message or metric")
				}
			}
		})
	}
}

func TestPreserveEventStructureAndOrder(t *testing.T) {
	const input = `{"z":{"docsExamined":17},"attr":{"items":[{},[],[null,false,3],{"jo@example.com":"private"}],"empty":{},"id":5},"msg":"private","t":{"extra":[null],"$date":"2026-01-03T11:00:00.000+01:00"},"s":"I","id":9,"c":"FUTURE"}`
	const want = `{"z":{"docsExamined":"###"},"attr":{"items":[{},[],["###","###","###"],{"jo@example.com":"###"}],"empty":{},"id":"###"},"msg":"###","t":{"extra":["###"],"$date":"2026-01-03T11:00:00.000+01:00"},"s":"I","id":9,"c":"###"}`
	path, out := filepath.Join(t.TempDir(), "mongod.log"), t.TempDir()
	put(t, path, []byte(input+"\n\n"+original))
	if err := Archive(context.Background(), path, out, nil); err != nil {
		t.Fatal(err)
	}
	if got := unpack(t, out)["log-0001.log"]; got != want+"\n\n"+expected+"\n" {
		t.Fatal("event order, keys, containers, timestamps or masks changed")
	}
}

func TestRejectUnsafeWireValues(t *testing.T) {
	for _, replacement := range []string{
		`"unknown":{"x":["private"]}`,
		`"unknown":{"x":"private","x":"###"}`,
		`"msg":"private","msg":"###"`,
		`"unknown":false`,
		`"unknown":[{"durationMillis":7}]`,
	} {
		line := strings.Replace(expected, `"unknown":"###"`, replacement, 1)
		if _, err := validatedRecord([]byte(line)); !errors.Is(err, errProtocol) {
			t.Fatalf("unsafe wire record accepted: %s", replacement)
		}
	}
}

// A supported input can grow beyond 1 MiB when each small number becomes "###".
func TestMaskExpansion(t *testing.T) {
	const count = 180000
	input := strings.Replace(original, `"unknown":"synthetic-private-value"`, `"unknown":[`+strings.Repeat("0,", count-1)+"0]", 1)
	path, out := filepath.Join(t.TempDir(), "mongod.log"), t.TempDir()
	put(t, path, []byte(input))
	if err := Archive(context.Background(), path, out, nil); err != nil {
		t.Fatal(err)
	}
	line := unpack(t, out)["log-0001.log"]
	if len(line) <= maxLine || !strings.Contains(line, `"unknown":[`+strings.Repeat(`"###",`, count-1)+`"###"]`) {
		t.Fatal("expanded array missing or truncated")
	}
}
