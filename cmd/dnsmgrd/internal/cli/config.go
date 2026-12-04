package cli

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/encoding/protojson"
	"sigs.k8s.io/yaml"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

//go:embed default_config.yaml
var defaultConfig []byte

var errEmptyHostname = errors.New("empty hostname")

// Defaults and the user's file are merged as maps, not as proto messages:
// proto.Merge would add a Duration from the file to the default's nanos.
// A key set in the file, even to zero or false, overrides the default.
func loadConfig(path string, hostname func() (string, error)) (*configv1.Config, error) {
	defaults, err := parseYAML(defaultConfig)
	if err != nil {
		return nil, fmt.Errorf("parse default config: %w", err)
	}

	raw, err := os.ReadFile(path) //nolint:gosec // the path is the --config flag
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}

	user, err := parseYAML(raw)
	if err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	merged, err := json.Marshal(mergeMaps(defaults, user))
	if err != nil {
		return nil, fmt.Errorf("merge config %s: %w", path, err)
	}

	cfg := &configv1.Config{}

	// protojson rejects unknown keys, so a typo in the file is an error.
	if err := protojson.Unmarshal(merged, cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	if err := defaultNodeID(cfg, hostname); err != nil {
		return nil, err
	}

	if err := protovalidate.Validate(cfg); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}

	return cfg, nil
}

func defaultNodeID(cfg *configv1.Config, hostname func() (string, error)) error {
	if cfg.GetNodeId() != "" {
		return nil
	}

	h, err := hostname()
	if err == nil && h == "" {
		err = errEmptyHostname
	}

	if err != nil {
		return fmt.Errorf("default node_id from hostname: %w", err)
	}

	cfg.NodeId = h

	return nil
}

func parseYAML(raw []byte) (map[string]any, error) {
	m := map[string]any{}

	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("unmarshal yaml: %w", err)
	}

	if m == nil {
		return map[string]any{}, nil
	}

	return m, nil
}

// A key without a value (YAML null) keeps the default.
func mergeMaps(dst, src map[string]any) map[string]any {
	for k, v := range src {
		if v == nil {
			continue
		}

		srcMap, srcIsMap := v.(map[string]any)
		dstMap, dstIsMap := dst[k].(map[string]any)

		if srcIsMap && dstIsMap {
			dst[k] = mergeMaps(dstMap, srcMap)

			continue
		}

		dst[k] = v
	}

	return dst
}
