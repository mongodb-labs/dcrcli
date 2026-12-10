// Copyright 2023 MongoDB Inc
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package fscopy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"mongo-diagnostic-collector/collectorconfig"
	"mongo-diagnostic-collector/collectorlogger"
	"mongo-diagnostic-collector/subprocess"
	"mongo-diagnostic-collector/termui"
)

// rsyncVanishedSources is rsync's "Partial transfer due to vanished source files".
// MongoDB rotates diagnostic.data (and sometimes logs) while we copy, so this is
// expected and the files that did transfer are still usable.
const rsyncVanishedSources = 24

func tolerateRsyncError(err error, log *collectorlogger.CollectorLogger) error {
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == rsyncVanishedSources {
		if log != nil {
			log.Warn("rsync exit 24 (vanished source files); keeping copied FTDC/log files")
		}
		return nil
	}
	return err
}

type RemoteCred struct {
	Username     string
	Available    bool
	CollectorLog *collectorlogger.CollectorLogger
}

func (rc *RemoteCred) Get(ui *termui.UI) error {
	ui.BeginStep("SSH username")
	ui.Note(
		"Only needed when MongoDB runs on other machines — your login there to copy FTDC and log files.",
		"Leave blank if every MongoDB node is on this machine. Help: "+termui.READMEPrerequisitesURL,
	)
	username, err := ui.AskInput("Username")
	if err != nil {
		return err
	}

	rc.Username = username
	rc.CollectorLog.Debug(fmt.Sprintf("passwordless ssh username %s:", rc.Username))

	if rc.Username == "" {
		ui.Warn("SSH username left empty; assuming all nodes are local")
		rc.Available = false
		rc.CollectorLog.Debug("passwordless ssh username left blank assuming all nodes local")
	} else {
		rc.Available = true
		rc.CollectorLog.Debug("passwordless ssh username provided")
		ui.Ok("SSH username: " + rc.Username)
	}

	ui.Blank()
	return nil
}

// GetFromConfig populates the SSH username from a config file instead of an interactive prompt.
func (rc *RemoteCred) GetFromConfig(c *collectorconfig.Config) {
	rc.Username = strings.TrimSpace(c.SSHUsername)
	if rc.Username == "" {
		rc.Available = false
		rc.CollectorLog.Debug("config ssh_username empty, assuming all nodes local")
	} else {
		rc.Available = true
		rc.CollectorLog.Debug(fmt.Sprintf("config ssh_username: %s", rc.Username))
	}
}

type SourceDir struct {
	IsLocal  bool
	Path     []byte
	Hostname []byte
	SyncPort uint
	Username []byte
}

type DestDir struct {
	Path []byte
}

// example rsync -a --include='mongod.log*' --exclude='*' --include='*/' ubuntu@ip-10-0-0-246:/home/ubuntu/testcluster/dbp/ .
type FSCopyJobWithPattern struct {
	CopyJobDetails  *FSCopyJob
	CurrentFileName string
	CollectorLog    *collectorlogger.CollectorLogger
}

func command(ctx context.Context, name string, arg ...string) *exec.Cmd {
	if ctx != nil {
		return subprocess.CommandContext(ctx, name, arg...)
	}
	return exec.Command(name, arg...)
}

func (fcjwp *FSCopyJobWithPattern) StartCopyWithPattern() error {
	if fcjwp.CopyJobDetails.Src.IsLocal {
		return fcjwp.StartCopyLocalWithPattern()
	}
	return fcjwp.StartCopyRemoteWithPattern()
}

func (fcjwp *FSCopyJobWithPattern) StartCopyLocalWithPattern() error {
	return nil
}

func (fcjwp *FSCopyJobWithPattern) StartCopyRemoteWithPattern() error {
	filepattern := fcjwp.CurrentFileName + "*"
	excludepattern := "*"

	fcjwp.CollectorLog.Debug(
		fmt.Sprintf(
			"preparing command rsync -az --include=%q --exclude=%q %s@%s:%s/ %s",
			filepattern,
			excludepattern,
			fcjwp.CopyJobDetails.Src.Username,
			fcjwp.CopyJobDetails.Src.Hostname,
			fcjwp.CopyJobDetails.Src.Path,
			fcjwp.CopyJobDetails.Dst.Path,
		),
	)

	// Pass patterns as argv. rsync interprets them itself; a local bash is not
	// needed, which also makes a native Windows rsync usable.
	args := rsyncPatternArgs(
		fcjwp.CopyJobDetails.Src,
		fcjwp.CopyJobDetails.Dst,
		fcjwp.CurrentFileName,
	)
	cmd := command(fcjwp.CopyJobDetails.Context, "rsync", args...)

	//commenting out the cmd.Stdout because it is being used to capture the output below.
	//cmd.Stdout = fcjwp.CopyJobDetails.Output

	// The CLI lets the user answer prompts in the terminal. A context-bound run
	// (web UI) has no terminal; ssh asks through SSH_ASKPASS instead.
	if fcjwp.CopyJobDetails.Context == nil {
		cmd.Stdin = os.Stdin
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = rsyncEnv(fcjwp.CopyJobDetails.SSHClientOptions)

	//Executing the rsync command
	fcjwp.CollectorLog.Debug("rsync command start")
	err := tolerateRsyncError(cmd.Run(), fcjwp.CollectorLog)
	if err != nil {
		fcjwp.CollectorLog.Debug(
			fmt.Sprintf("StartCopyRemoteWithPattern: error doing remote copy job wait %v", err),
		)
		return fmt.Errorf("StartCopyRemoteWithPattern: error doing remote copy job wait %w", err)
	}
	return nil

	// Removing stderr pipe for now. cmd.StderrPipe() The error produced by the command will appear in real time in the terminal.
	/*	stderr, err := cmd.StderrPipe()
		if err != nil {
			return err
		}

		fcjwp.CollectorLog.Debug("rsync command start")
		err = cmd.Start()
		if err != nil {
			return err
		}

		_, err = io.ReadAll(stderr)
		if err != nil {
			_ = cmd.Process.Kill()
			fcjwp.CollectorLog.Debug(
				fmt.Sprintf("StartCopyRemoteWithPattern: Error reading from stderr pipe %w", err),
			)
			return fmt.Errorf("StartCopyRemoteWithPattern: Error reading from stderr pipe %w", err)
		}

		err = cmd.Wait()
		if err != nil {
			fcjwp.CollectorLog.Debug(
				fmt.Sprintf("StartCopyRemoteWithPattern: error doing remote copy job wait %w", err),
			)
			return fmt.Errorf("StartCopyRemoteWithPattern: error doing remote copy job wait %w", err)
		}
		return nil
	*/
}

func rsyncPatternArgs(src SourceDir, dst DestDir, filename string) []string {
	return []string{
		"-az",
		"--include=" + filename + "*",
		"--exclude=*",
		fmt.Sprintf("%s@%s:%s/", src.Username, src.Hostname, src.Path),
		string(dst.Path),
	}
}

// Copy job
// state:
// N - not started
// P - Progressing
// A - Aborted
// C - Completed successfully
type FSCopyJob struct {
	IncludeFileGlob  string
	Context          context.Context
	Src              SourceDir
	Dst              DestDir
	State            string
	Output           *bytes.Buffer
	CollectorLog     *collectorlogger.CollectorLogger
	SSHClientOptions []string
}

// currently only run for remote source directories
func (fcj *FSCopyJob) StartCopyRemote() error {
	// var cmd *exec.Cmd

	fcj.CollectorLog.Debug(fmt.Sprintf("preparing command rsync -az %s@%s:%s/ %s",
		fcj.Src.Username,
		fcj.Src.Hostname,
		fcj.Src.Path,
		fcj.Dst.Path))

	args := []string{"-az"}
	if fcj.IncludeFileGlob != "" {
		args = append(args, "--include=*/", "--include="+fcj.IncludeFileGlob, "--exclude=*")
	}
	args = append(args, fmt.Sprintf("%s@%s:%s", fcj.Src.Username, fcj.Src.Hostname, fcj.Src.Path), string(fcj.Dst.Path))
	cmd := command(fcj.Context, "rsync", args...)

	//cmd.Stdout = fcj.Output
	// See above: only the interactive CLI path reads the terminal.
	if fcj.Context == nil {
		cmd.Stdin = os.Stdin
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = rsyncEnv(fcj.SSHClientOptions)

	fcj.CollectorLog.Debug("starting rsync command")
	err := tolerateRsyncError(cmd.Run(), fcj.CollectorLog)
	if err != nil {
		fcj.CollectorLog.Debug(fmt.Sprintf("error doing remote copy job wait %v", err))
		return fmt.Errorf("error doing remote copy job wait %w", err)
	}
	return nil

	/*	stderr, err := cmd.StderrPipe()
		if err != nil {
			return err
		}

		fcj.CollectorLog.Debug("starting rsync command")
		err = cmd.Start()
		if err != nil {
			return err
		}

		_, err = io.ReadAll(stderr)
		if err != nil {
			_ = cmd.Process.Kill()
			fcj.CollectorLog.Debug(fmt.Sprintf("error reading from stderr pipe %w", err))
			return fmt.Errorf("error reading from stderr pipe %w", err)
		}

		err = cmd.Wait()
		if err != nil {
			fcj.CollectorLog.Debug(fmt.Sprintf("error doing remote copy job wait %w", err))
			return fmt.Errorf("error doing remote copy job wait %w", err)
		}

		return nil
	*/

}

func (fcj *FSCopyJob) StartCopyLocal() error {
	return nil
}

func (fcj *FSCopyJob) StartCopy() error {
	if fcj.Src.IsLocal {
		return fcj.StartCopyLocal()
	}
	return fcj.StartCopyRemote()
}

func rsyncEnv(sshClientOptions []string) []string {
	env := os.Environ()
	rsh := rsyncSSHFromOptions(sshClientOptions)
	if rsh == "" {
		return env
	}
	return append(env, "RSYNC_RSH="+rsh)
}

func rsyncSSHFromOptions(sshClientOptions []string) string {
	if len(sshClientOptions) == 0 {
		return ""
	}
	parts := append([]string{"ssh"}, sshClientOptions...)
	for _, p := range parts {
		if p == "" || strings.ContainsAny(p, " \t\n\r\"'`$&|;<>(){}[]*?!~\\") {
			return ""
		}
	}
	return strings.Join(parts, " ")
}
