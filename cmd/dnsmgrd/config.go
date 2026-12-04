package main

import (
	"errors"
	"fmt"
	"os"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"sigs.k8s.io/yaml"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

const (
	defaultMaxServers = 3
	defaultDebounce   = 200 * time.Millisecond
	defaultRescan     = 30 * time.Second
)

var errEmptyHostname = errors.New("empty hostname")

// defaults is the only place default values live; node_id defaults to the
// hostname in loadConfig.
func defaults() *configv1.Config {
	return &configv1.Config{
		MaxServers:     proto.Uint32(defaultMaxServers),
		ResolvConfPath: "/etc/resolv.conf",
		ApplyMode:      "auto",
		StateDir:       "/var/lib/dnsmgr",
		Backup:         &configv1.Backup{Required: new(true), RequireMountpoint: new(true)},
		DriftPolicy:    "report",
		Debounce:       durationpb.New(defaultDebounce),
		RescanInterval: durationpb.New(defaultRescan),
		Listen: &configv1.Listen{
			UnixSocket:     "/run/dnsmgr/grpc.sock",
			UnixSocketMode: "0600",
		},
		Log: &configv1.Log{Level: "info", Format: "text"},
	}
}

// loadConfig reads YAML, rejects unknown keys, lays it over the defaults and
// validates the result. Fields set in the file, even to zero or false,
// override the defaults.
func loadConfig(path string, hostname func() (string, error)) (*configv1.Config, error) {
	user, err := readConfig(path)
	if err != nil {
		return nil, err
	}

	cfg := defaults()
	proto.Merge(cfg, user)
	// Merge combines messages field by field: a Duration from the file
	// would be added to the default's nanos. Take it whole.
	if user.GetDebounce() != nil {
		cfg.Debounce = user.GetDebounce()
	}

	if user.GetRescanInterval() != nil {
		cfg.RescanInterval = user.GetRescanInterval()
	}

	if cfg.GetNodeId() == "" {
		h, err := hostname()
		if err == nil && h == "" {
			err = errEmptyHostname
		}

		if err != nil {
			return nil, fmt.Errorf("default node_id from hostname: %w", err)
		}

		cfg.NodeId = h
	}

	if err := protovalidate.Validate(cfg); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}

	return cfg, nil
}

func readConfig(path string) (*configv1.Config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the path is the --config flag
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	js, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	user := &configv1.Config{}
	if err := protojson.Unmarshal(js, user); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	return user, nil
}
