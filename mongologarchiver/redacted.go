package mongologarchiver

import (
	"encoding/json"
	"errors"

	"mongo-diagnostic-collector/logredact"
	"mongo-diagnostic-collector/mongosh"
)

// Keep shell error text and customer-supplied log paths out of collector logs.
func redactLogs(mongo *mongosh.CaptureGetMongoData, dir string, remote *logredact.Remote) error {
	var log struct {
		Destination string
		Path        string
	}
	if mongo.RunGetMongoDLogDetails() != nil || json.Unmarshal(mongo.Getparsedjsonoutput.Bytes(), &log) != nil || log.Destination != "file" || log.Path == "" {
		return errors.New("redaction requires a readable MongoDB systemLog file configuration")
	}
	return logredact.Archive(mongo.Context, log.Path, dir, remote)
}
