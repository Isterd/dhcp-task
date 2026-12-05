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
	"google.golang.org/protobuf/reflect/protoreflect"
	"sigs.k8s.io/yaml"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

//go:embed default_config.yaml
var defaultConfig []byte

var (
	errEmptyHostname    = errors.New("empty hostname")
	errDuplicateKey     = errors.New("key set twice")
	errUnknownEnumValue = errors.New("unknown value")
	errCluster          = errors.New("invalid cluster")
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

	if err := validateCluster(cfg); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}

	return cfg, nil
}

// validateCluster checks what protovalidate cannot express per field: the
// peers each role needs and that no peer is this node.
func validateCluster(cfg *configv1.Config) error {
	c := cfg.GetCluster()
	peers := c.GetPeers()

	switch c.GetRole() { //nolint:exhaustive // protovalidate rejects the rest
	case configv1.Role_ROLE_STANDALONE:
		switch {
		case len(peers) > 0:
			return fmt.Errorf("cluster.peers: %w: standalone has no peers", errCluster)
		case c.GetListen() != "":
			return fmt.Errorf("cluster.listen: %w: standalone has no cluster listener", errCluster)
		}

		return nil
	case configv1.Role_ROLE_FOLLOWER:
		if len(peers) != 1 {
			return fmt.Errorf(
				"cluster.peers: %w: a follower has exactly one peer, its primary; got %d",
				errCluster,
				len(peers),
			)
		}
	case configv1.Role_ROLE_PRIMARY:
		if len(peers) == 0 {
			return fmt.Errorf("cluster.peers: %w: a primary needs at least one follower", errCluster)
		}
	}

	if c.GetListen() == "" {
		return fmt.Errorf("cluster.listen: %w: required for %s", errCluster, c.GetRole())
	}

	return uniquePeers(cfg.GetNodeId(), peers)
}

func uniquePeers(self string, peers []*configv1.Peer) error {
	seen := map[string]bool{self: true}
	for i, p := range peers {
		if seen[p.GetNodeId()] {
			return fmt.Errorf(
				"cluster.peers[%d].node_id: %w: %q is this node or another peer",
				i,
				errCluster,
				p.GetNodeId(),
			)
		}

		seen[p.GetNodeId()] = true
	}

	return nil
}

func unmarshal(m map[string]any) (*configv1.Config, error) {
	if err := normalizeEnums(m, (&configv1.Config{}).ProtoReflect().Descriptor()); err != nil {
		return nil, err
	}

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

// normalizeEnums rewrites short enum values from YAML ("info") into proto
// value names ("LOG_LEVEL_INFO"): protojson accepts only the latter.
func normalizeEnums(m map[string]any, md protoreflect.MessageDescriptor) error {
	for key, value := range m {
		fd := md.Fields().ByName(protoreflect.Name(key))
		if fd == nil || fd.IsList() || fd.IsMap() {
			continue // unknown keys are reported by protojson
		}

		var err error

		switch fd.Kind() { //nolint:exhaustive // only enums and nested messages hold enums
		case protoreflect.EnumKind:
			err = normalizeEnum(m, key, fd.Enum())
		case protoreflect.MessageKind:
			if sub, ok := value.(map[string]any); ok {
				err = normalizeEnums(sub, fd.Message())
				if err != nil {
					err = fmt.Errorf("%s.%w", key, err)
				}
			}
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func normalizeEnum(m map[string]any, key string, ed protoreflect.EnumDescriptor) error {
	short, ok := m[key].(string)
	if !ok {
		return nil // a number is left to protojson
	}

	name, err := enumValueName(ed, short)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}

	m[key] = name

	return nil
}

// enumValueName takes the prefix from the zero value: LOG_LEVEL_UNSPECIFIED
// gives LOG_LEVEL_, so "info" becomes LOG_LEVEL_INFO. Full names pass as is.
func enumValueName(ed protoreflect.EnumDescriptor, short string) (string, error) {
	values := ed.Values()

	if values.ByName(protoreflect.Name(short)) != nil {
		return short, nil
	}

	zero := values.ByNumber(0).Name()
	prefix := strings.TrimSuffix(string(zero), "UNSPECIFIED")
	name := protoreflect.Name(prefix + strings.ToUpper(short))

	if values.ByName(name) == nil || name == zero {
		return "", fmt.Errorf(
			"%w %q, allowed: %s",
			errUnknownEnumValue,
			short,
			allowedValues(values, prefix),
		)
	}

	return string(name), nil
}

// allowedValues lists the short names a person writes: "debug, info".
func allowedValues(values protoreflect.EnumValueDescriptors, prefix string) string {
	names := make([]string, 0, values.Len())

	for i := range values.Len() {
		v := values.Get(i)
		if v.Number() == 0 {
			continue
		}

		names = append(names, strings.ToLower(strings.TrimPrefix(string(v.Name()), prefix)))
	}

	return strings.Join(names, ", ")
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
