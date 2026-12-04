package config

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/encoding/protojson"
	"sigs.k8s.io/yaml"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

//go:embed default_config.yaml
var defaultConfig []byte

var (
	errEmptyHostname = errors.New("empty hostname")
	errDuplicateKey  = errors.New("key set twice")
)

// Defaults returns the embedded defaults, unvalidated: backup.dir and
// node_id have no default.
func Defaults() (*configv1.Config, error) {
	defaults, err := parseYAML(defaultConfig)
	if err != nil {
		return nil, fmt.Errorf("parse default config: %w", err)
	}

	cfg, err := unmarshal(defaults)
	if err != nil {
		return nil, fmt.Errorf("parse default config: %w", err)
	}

	return cfg, nil
}

// Load merges the file over the defaults as maps, not as proto messages:
// proto.Merge would add a Duration from the file to the default's nanos.
// A key set in the file, even to zero or false, overrides the default;
// null and "" keep it, as proto.Merge did for fields without presence.
func Load(path string, hostname func() (string, error)) (*configv1.Config, error) {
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

	user, err = snakeKeys(user)
	if err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	cfg, err := unmarshal(mergeMaps(defaults, user))
	if err != nil {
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

func unmarshal(m map[string]any) (*configv1.Config, error) {
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("marshal json: %w", err)
	}

	cfg := &configv1.Config{}

	// protojson rejects unknown keys, so a typo in the file is an error.
	if err := protojson.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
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

// snakeKeys accepts protojson's lowerCamelCase names (maxServers) next to
// the proto names, as protojson did when the file was parsed on its own.
func snakeKeys(m map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(m))

	for k, v := range m {
		key := snake(k)
		if _, ok := out[key]; ok {
			return nil, fmt.Errorf("%s: %w", key, errDuplicateKey)
		}

		if sub, ok := v.(map[string]any); ok {
			conv, err := snakeKeys(sub)
			if err != nil {
				return nil, fmt.Errorf("%s.%w", key, err)
			}

			v = conv
		}

		out[key] = v
	}

	return out, nil
}

func snake(s string) string {
	var b strings.Builder

	for _, r := range s {
		if unicode.IsUpper(r) {
			b.WriteByte('_')

			r = unicode.ToLower(r)
		}

		b.WriteRune(r)
	}

	return b.String()
}

func mergeMaps(dst, src map[string]any) map[string]any {
	for k, v := range src {
		if v == nil || v == "" {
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
