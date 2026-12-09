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

package ftdcarchiver

import (
	"fmt"
	"os"
	"strings"

	"mongo-diagnostic-collector/archiver"
	"mongo-diagnostic-collector/collectoroutdir"
	"mongo-diagnostic-collector/fscopy"
	"mongo-diagnostic-collector/mongosh"
)

type RemoteFTDCarchive struct {
	Mongo             mongosh.CaptureGetMongoData
	DiagnosticDirPath string
	FTDCArchiveFile   *os.File
	Outputdir         *collectoroutdir.CollectorOutputDir
	TempOutputdir     *collectoroutdir.CollectorOutputDir
	RemoteCopyJob     *fscopy.FSCopyJob
}

func (fa *RemoteFTDCarchive) getDiagnosticDataDirPath() error {
	err := fa.Mongo.RunGetCommandDiagnosticDataCollectionDirectoryPath()
	if err != nil {
		return fmt.Errorf("Error in getDiagnosticDataDirPath: %w", err)
	}

	fa.DiagnosticDirPath = fa.Mongo.Getparsedjsonoutput.String()
	fa.DiagnosticDirPath = trimQuote(fa.DiagnosticDirPath)

	return nil
}

func (fa *RemoteFTDCarchive) createFTDCTarArchiveFile() error {
	var err error
	fa.FTDCArchiveFile, err = os.Create(fa.Outputdir.Path() + "/ftdcarchive.tar.gz")
	if err != nil {
		return fmt.Errorf("Error in createFTDCTarArchiveFile: %w", err)
	}
	return nil
}

func (fa *RemoteFTDCarchive) archiveMetricsFiles() error {
	err := archiver.TarWithPatternMatch(
		fa.TempOutputdir.Path(),
		MetricsFileSearchPattern,
		fa.FTDCArchiveFile,
	)
	if err != nil {
		return fmt.Errorf("Error in archiveMetricsFiles %w", err)
	}
	return nil
}

func (fa *RemoteFTDCarchive) remoteCopyFTDCfilesToTemp() error {
	// Start from an empty staging directory so the archive holds only the files
	// copied now, not leftovers from an earlier run for the same host.
	if err := fa.TempOutputdir.ResetStaging(); err != nil {
		return fmt.Errorf("Error in remoteCopyFTDCfilesToTemp %w", err)
	}
	// we need to setup remote copy job and then put it in motion
	fa.RemoteCopyJob.Src.Path = []byte(fa.DiagnosticDirPath)
	// Match the same dated metrics files as MetricsFileSearchPattern on the
	// source host. Other files (including server logs) must not enter staging.
	fa.RemoteCopyJob.IncludeFileGlob = strings.ReplaceAll("metrics.YYYY-YY-YYTYY-YY-YYZ-YYYYY", "Y", "[0-9]")
	err := fa.RemoteCopyJob.StartCopy()
	if err != nil {
		return fmt.Errorf("Error in remoteCopyFTDCfilesToTemp %w", err)
	}
	return nil
}

func (fa *RemoteFTDCarchive) Start() error {
	// The staged copy is only needed to build the archive.
	defer func() { _ = fa.TempOutputdir.RemoveStaging() }()

	err := fa.createFTDCTarArchiveFile()
	if err != nil {
		return fmt.Errorf("Error in RemoteFTDCarchive.Start: %w", err)
	}
	err = fa.getDiagnosticDataDirPath()
	if err != nil {
		return fmt.Errorf("Error in RemoteFTDCarchive.Start: %w", err)
	}

	err = fa.remoteCopyFTDCfilesToTemp()
	if err != nil {
		return fmt.Errorf("Error in RemoteFTDCarchive.Start: %w", err)
	}

	err = fa.archiveMetricsFiles()
	if err != nil {
		return fmt.Errorf("Error in RemoteFTDCarchive.Start: %w", err)
	}

	return nil
}
