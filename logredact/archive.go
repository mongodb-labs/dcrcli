package logredact

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"mongo-diagnostic-collector/subprocess"
)

var ErrPartial = errors.New("partial redacted log archive; see summary.json for omission counts")
var errProtocol = errors.New("invalid or interrupted jq redaction stream")

type omissions struct {
	Malformed int64 `json:"malformed"`
	Oversized int64 `json:"oversized"`
}

type summary struct {
	Version   int   `json:"version"`
	Files     int   `json:"files_seen"`
	Discarded int   `json:"files_unreadable_or_corrupt"`
	Records   int64 `json:"records_exported"`
	omissions
}

func member(t *tar.Writer, name string, size int64, r io.Reader) error {
	if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: size}); err != nil {
		return err
	}
	_, err := io.CopyN(t, r, size)
	return err
}

func readMember(s *bufio.Scanner, t *tar.Writer, dir string, stats *summary) error {
	f, err := os.CreateTemp(dir, ".redacted-records-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	var records int64
	var omitted omissions
	writer := bufio.NewWriter(f)
	for s.Scan() {
		line := s.Bytes()
		if string(line) == "discard" {
			stats.Discarded++
			return nil
		}
		switch string(line) {
		case "blank":
			if err := writer.WriteByte('\n'); err != nil {
				return err
			}
			continue
		case "oversized":
			omitted.Oversized++
			continue
		case "malformed":
			omitted.Malformed++
			continue
		}
		if n, ok := strings.CutPrefix(string(line), "end "); ok {
			count, err := strconv.ParseInt(n, 10, 64)
			if err != nil || count < 0 || strconv.FormatInt(count, 10) != n {
				return errProtocol
			}
			stats.Malformed += omitted.Malformed
			stats.Oversized += omitted.Oversized + count
			if err := writer.Flush(); err != nil {
				return err
			}
			if records == 0 {
				return nil
			}
			size, err := f.Seek(0, io.SeekCurrent)
			if err != nil {
				return err
			}
			if _, err = f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			stats.Records += records
			return member(t, fmt.Sprintf("log-%04d.log", stats.Files), size, f)
		}
		safe, err := validatedRecord(line)
		if err != nil {
			if err == errProtocol {
				return err
			}
			omitted.Malformed++
			continue
		}
		if _, err := writer.Write(safe); err != nil {
			return err
		}
		if err := writer.WriteByte('\n'); err != nil {
			return err
		}
		records++
	}
	return errProtocol
}

func consume(r io.Reader, t *tar.Writer, dir string, stats *summary) error {
	s := bufio.NewScanner(r)
	// A one-byte input value (e.g. 0) plus its delimiter can expand to six
	// bytes after masking. Allow room for the expanded JSON on the wire.
	s.Buffer(make([]byte, 4096), 4*maxLine+2)
	if !s.Scan() || s.Text() != protocol {
		return errProtocol
	}
	for s.Scan() {
		switch s.Text() {
		case "file":
			stats.Files++
			if err := readMember(s, t, dir, stats); err != nil {
				return err
			}
		case "done":
			if s.Scan() || s.Err() != nil {
				return errProtocol
			}
			return nil
		default:
			return errProtocol
		}
	}
	return errProtocol
}

type Remote struct {
	Interactive bool
	User, Host  string
	Options     []string
}

var sshUser = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.@\\-]*[$]?$`)
var sshHost = regexp.MustCompile(`^[a-zA-Z0-9:\[][a-zA-Z0-9_.:\[\]-]*$`)

func (r Remote) stream(ctx context.Context, path string, w io.Writer) error {
	if !sshUser.MatchString(r.User) || !sshHost.MatchString(r.Host) {
		return errors.New("invalid SSH destination for jq redaction")
	}
	args := append([]string{}, r.Options...)
	args = append(args, "-T", "-l", r.User, "--", r.Host, "bash -s")
	var cmd *exec.Cmd
	if r.Interactive {
		cmd = exec.CommandContext(ctx, "ssh", args...)
	} else {
		cmd = subprocess.CommandContext(ctx, "ssh", args...)
	}
	if strings.ContainsRune(path, 0) {
		return errors.New("invalid MongoDB log path")
	}
	// ssh invokes a constant command. Quote the path as literal shell data,
	// including quotes, newlines and substitutions in customer file names.
	var script strings.Builder
	for _, v := range [][2]string{{"path", path}, {"filter", filter}, {"policy", policyJSON}, {"protocol", protocol}, {"rotation", rotationPattern}, {"limit", strconv.Itoa(maxLine)}} {
		fmt.Fprintf(&script, "%s='%s'\n", v[0], strings.ReplaceAll(v[1], "'", "'\"'\"'"))
	}
	script.WriteString(remoteScript)
	cmd.Stdin = strings.NewReader(script.String())
	cmd.Stdout = w
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			switch exitErr.ExitCode() {
			case 127:
				return errors.New("remote redaction requires bash and jq 1.6 or newer on the SSH PATH")
			case 126:
				return errors.New("remote redaction command cannot execute; check the SSH account permissions")
			case 255:
				return errors.New("SSH to the MongoDB host failed; check host-key verification and authentication")
			}
		}
		return errors.New("remote jq redaction failed; check jq version, log path and file access")
	}
	return nil
}

// Archive publishes only after both the producer and archive writers succeed.
func Archive(ctx context.Context, path, dir string, remote *Remote) error {
	if ctx == nil {
		ctx = context.Background()
	}
	f, err := os.CreateTemp(dir, ".redacted-archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		var err error
		if remote == nil {
			err = stream(ctx, path, writer)
		} else {
			err = remote.stream(ctx, path, writer)
		}
		writer.CloseWithError(err)
		done <- err
	}()
	stats := summary{Version: 3}
	err = consume(reader, tw, dir, &stats)
	reader.Close()
	if err != nil {
		cancel()
	}
	sourceErr := <-done
	if sourceErr != nil && !errors.Is(sourceErr, io.ErrClosedPipe) {
		return sourceErr
	}
	if err != nil {
		return err
	}
	if stats.Records == 0 {
		return fmt.Errorf("no usable structured log records (files %d, unreadable %d, malformed or unsupported %d, oversized %d)", stats.Files, stats.Discarded, stats.Malformed, stats.Oversized)
	}
	b, err := json.MarshalIndent(stats, "", "  ")
	if err != nil {
		return err
	}
	if err = member(tw, "summary.json", int64(len(b)), bytes.NewReader(b)); err != nil {
		return err
	}
	for _, c := range []io.Closer{tw, gz, f} {
		if err = c.Close(); err != nil {
			return err
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, "logarchive.redacted.tar.gz")); err != nil {
		return err
	}
	if stats.Discarded > 0 || stats.Malformed > 0 || stats.Oversized > 0 {
		return ErrPartial
	}
	return nil
}
