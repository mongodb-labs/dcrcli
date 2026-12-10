package collectorconfig

import (
	"golang.org/x/sys/windows"
	"path/filepath"
)

func logPolicyDirectory() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mongo-diagnostic-collector"), nil
}
