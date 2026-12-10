// Package logredact masks client data on the MongoDB host before export.
package logredact

import (
	"bufio"
	"compress/gzip"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const maxLine = 1 << 20
const protocol = "mdc-jq-v3"
const rotationPattern = `^(\.([0-9]+|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}[-:][0-9]{2}[-:][0-9]{2}(\.[0-9]+)?Z?))?(\.gz)?$`

var rotation = regexp.MustCompile(rotationPattern)

//go:embed redact.jq
var filter string

//go:embed policy.json
var policyJSON string

//go:embed remote.sh
var remoteScript string

var errSource = errors.New("source file unreadable or corrupt")
var errJQ = errors.New("jq redaction failed on the MongoDB host")
var errMissingJQ = errors.New("redacted logs require jq 1.6 or newer on the MongoDB host's PATH")

func jqArgs() []string {
	return []string{"-RrcM", "--argjson", "policy", policyJSON, "--argjson", "limit", strconv.Itoa(maxLine), filter}
}

// Feed at most one bounded record at a time to jq. Count and consume an
// oversized line through its newline so its tail cannot become another event.
func feedLines(ctx context.Context, input io.Reader, dst io.Writer) (int64, error) {
	r := bufio.NewReaderSize(input, maxLine+2)
	var oversized int64
	for {
		if err := ctx.Err(); err != nil {
			return oversized, err
		}
		line, err := r.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			oversized++
			for err == bufio.ErrBufferFull {
				if ctx.Err() != nil {
					return oversized, ctx.Err()
				}
				_, err = r.ReadSlice('\n')
			}
		} else if len(line) > 0 {
			if _, e := dst.Write(line); e != nil {
				return oversized, e
			}
		}
		if err == io.EOF {
			return oversized, nil
		}
		if err != nil {
			return oversized, errSource
		}
	}
}

func emitFile(ctx context.Context, jq, path string, info os.FileInfo, w io.Writer) error {
	f, err := os.Open(path)
	if err != nil {
		return errSource
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(opened, info) {
		return errSource
	}
	snapshot := &io.LimitedReader{R: f, N: opened.Size()}
	var input io.Reader = snapshot
	if strings.HasSuffix(path, ".gz") {
		gz, e := gzip.NewReader(input)
		if e != nil {
			return errSource
		}
		defer gz.Close()
		input = gz
	}
	cmd := exec.CommandContext(ctx, jq, jqArgs()...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	cmd.Stdout = w
	if err = cmd.Start(); err != nil {
		return errJQ
	}
	n, readErr := feedLines(ctx, input, stdin)
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		return errJQ
	}
	if readErr != nil {
		return readErr
	}
	if snapshot.N != 0 {
		return errSource
	}
	_, err = fmt.Fprintf(w, "end %d\n", n)
	return err
}

func stream(ctx context.Context, path string, w io.Writer) error {
	jq, err := exec.LookPath("jq")
	if err != nil {
		return errMissingJQ
	}
	dir, base := filepath.Split(filepath.Clean(path))
	if !filepath.IsAbs(path) || base == "" {
		return errors.New("absolute MongoDB log path required")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return errSource
	}
	if _, err = fmt.Fprintln(w, protocol); err != nil {
		return err
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), base)
		if !ok || !rotation.MatchString(suffix) || entry.Type()&os.ModeType != 0 {
			continue
		}
		if _, err = fmt.Fprintln(w, "file"); err != nil {
			return err
		}
		info, e := entry.Info()
		if e != nil {
			err = errSource
		} else {
			err = emitFile(ctx, jq, filepath.Join(dir, entry.Name()), info, w)
		}
		if errors.Is(err, errSource) {
			_, err = fmt.Fprintln(w, "discard")
		}
		if err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(w, "done")
	return err
}
