//go:build !windows

package collectorconfig

func logPolicyDirectory() (string, error) { return "/etc/mongo-diagnostic-collector", nil }
