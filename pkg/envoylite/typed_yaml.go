package envoylite

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	bootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/anypb"
	"gopkg.in/yaml.v3"
)

// typedConfig packs m into an Any. Packing a generated Envoy message cannot
// fail in practice; if it ever does, the returned Any has no type URL and the
// validation in renderBootstrapYAML refuses the whole bootstrap.
func typedConfig(m proto.Message) *anypb.Any {
	packed, err := anypb.New(m)
	if err != nil {
		return &anypb.Any{}
	}
	return packed
}

// renderBootstrapYAML validates b against Envoy's typed schema and renders it
// as reviewable YAML. An invalid bootstrap is never emitted.
func renderBootstrapYAML(headComment string, b *bootstrapv3.Bootstrap) (string, error) {
	if err := validateTypedMessage(b.ProtoReflect(), "bootstrap"); err != nil {
		return "", fmt.Errorf("generated Envoy bootstrap is invalid: %w", err)
	}
	root, err := messageYAML(b.ProtoReflect())
	if err != nil {
		return "", err
	}
	doc := &yaml.Node{Kind: yaml.DocumentNode, HeadComment: headComment, Content: []*yaml.Node{root}}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// validateTypedMessage runs the protoc-gen-validate rules on m, refuses
// deprecated fields and enum values, and repeats both for every nested
// message, unpacking google.protobuf.Any through the global type registry.
// Bootstrap.ValidateAll alone does not descend into typed Any configs.
func validateTypedMessage(m protoreflect.Message, path string) error {
	if validator, ok := m.Interface().(interface{ ValidateAll() error }); ok {
		if err := validator.ValidateAll(); err != nil {
			return fmt.Errorf("%s (%s): %w", path, m.Descriptor().FullName(), err)
		}
	}
	var walkErr error
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		fieldPath := path + "." + string(fd.Name())
		if opts, ok := fd.Options().(*descriptorpb.FieldOptions); ok && opts.GetDeprecated() {
			walkErr = fmt.Errorf("%s uses deprecated field %s", fieldPath, fd.FullName())
			return false
		}
		check := func(kind protoreflect.Kind, enum protoreflect.EnumDescriptor, item protoreflect.Value, itemPath string) error {
			switch kind {
			case protoreflect.EnumKind:
				ev := enum.Values().ByNumber(item.Enum())
				if ev == nil {
					return fmt.Errorf("%s has unknown enum value %d", itemPath, item.Enum())
				}
				if opts, ok := ev.Options().(*descriptorpb.EnumValueOptions); ok && opts.GetDeprecated() {
					return fmt.Errorf("%s uses deprecated enum value %s", itemPath, ev.FullName())
				}
			case protoreflect.MessageKind, protoreflect.GroupKind:
				return validateNestedMessage(item.Message(), itemPath)
			}
			return nil
		}
		switch {
		case fd.IsList():
			list := v.List()
			for i := 0; i < list.Len() && walkErr == nil; i++ {
				walkErr = check(fd.Kind(), fd.Enum(), list.Get(i), fmt.Sprintf("%s[%d]", fieldPath, i))
			}
		case fd.IsMap():
			mv := fd.MapValue()
			v.Map().Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
				walkErr = check(mv.Kind(), mv.Enum(), item, fmt.Sprintf("%s[%s]", fieldPath, k.String()))
				return walkErr == nil
			})
		default:
			walkErr = check(fd.Kind(), fd.Enum(), v, fieldPath)
		}
		return walkErr == nil
	})
	return walkErr
}

func validateNestedMessage(m protoreflect.Message, path string) error {
	if m.Descriptor().FullName() != anyFullName {
		return validateTypedMessage(m, path)
	}
	inner, err := unpackAny(m)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return validateTypedMessage(inner.ProtoReflect(), path+"<"+string(proto.MessageName(inner))+">")
}

const anyFullName protoreflect.FullName = "google.protobuf.Any"

func unpackAny(m protoreflect.Message) (proto.Message, error) {
	anyMsg, ok := m.Interface().(*anypb.Any)
	if !ok {
		return nil, fmt.Errorf("unexpected Any implementation %T", m.Interface())
	}
	inner, err := anyMsg.UnmarshalNew()
	if err != nil {
		return nil, fmt.Errorf("unresolved typed config %q: %w", anyMsg.GetTypeUrl(), err)
	}
	return inner, nil
}

// explicitFields are emitted even at their proto3 default so a reviewer can
// see every fail-closed and inspection-coverage decision in the YAML.
var explicitFields = map[protoreflect.FullName]bool{
	"envoy.extensions.filters.http.ext_authz.v3.ExtAuthz.failure_mode_allow":          true,
	"envoy.extensions.filters.http.ext_authz.v3.BufferSettings.allow_partial_message": true,
	"envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor.failure_mode_allow":  true,
	"envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor.observability_mode":  true,
	"envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor.allow_mode_override": true,
	"envoy.extensions.filters.http.ext_proc.v3.ProcessingMode.request_header_mode":    true,
	"envoy.extensions.filters.http.ext_proc.v3.ProcessingMode.response_header_mode":   true,
	"envoy.extensions.filters.http.ext_proc.v3.ProcessingMode.request_body_mode":      true,
	"envoy.extensions.filters.http.ext_proc.v3.ProcessingMode.response_body_mode":     true,
	"envoy.extensions.filters.http.ext_proc.v3.ProcessingMode.request_trailer_mode":   true,
	"envoy.extensions.filters.http.ext_proc.v3.ProcessingMode.response_trailer_mode":  true,
	"envoy.extensions.filters.http.jwt_authn.v3.JwtProvider.forward":                  true,
	"envoy.config.cluster.v3.Cluster.lb_policy":                                       true,
}

func messageYAML(m protoreflect.Message) (*yaml.Node, error) {
	switch m.Descriptor().FullName() {
	case anyFullName:
		inner, err := unpackAny(m)
		if err != nil {
			return nil, err
		}
		node, err := messageYAML(inner.ProtoReflect())
		if err != nil {
			return nil, err
		}
		typeURL := m.Interface().(*anypb.Any).GetTypeUrl()
		node.Content = append([]*yaml.Node{quotedYAML("@type"), quotedYAML(typeURL)}, node.Content...)
		return node, nil
	case "google.protobuf.Duration":
		raw, err := protojson.Marshal(m.Interface())
		if err != nil {
			return nil, err
		}
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}, nil
	case "google.protobuf.Struct", "google.protobuf.Value", "google.protobuf.ListValue":
		raw, err := protojson.Marshal(m.Interface())
		if err != nil {
			return nil, err
		}
		var tree any
		if err := json.Unmarshal(raw, &tree); err != nil {
			return nil, err
		}
		return jsonYAML(tree)
	}
	if isWrapper(m.Descriptor()) {
		fd := m.Descriptor().Fields().ByName("value")
		return scalarYAML(fd.Kind(), fd, m.Get(fd))
	}
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !m.Has(fd) && !explicitFields[fd.FullName()] {
			continue
		}
		value, err := fieldYAML(fd, m.Get(fd))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", fd.FullName(), err)
		}
		node.Content = append(node.Content, plainKeyYAML(string(fd.Name())), value)
	}
	return node, nil
}

func isWrapper(md protoreflect.MessageDescriptor) bool {
	return md.ParentFile().Package() == "google.protobuf" && strings.HasSuffix(string(md.Name()), "Value") &&
		md.Name() != "Value" && md.Fields().Len() == 1 && md.Fields().Get(0).Name() == "value"
}

func fieldYAML(fd protoreflect.FieldDescriptor, v protoreflect.Value) (*yaml.Node, error) {
	switch {
	case fd.IsList():
		seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		list := v.List()
		for i := 0; i < list.Len(); i++ {
			item, err := scalarYAML(fd.Kind(), fd, list.Get(i))
			if err != nil {
				return nil, err
			}
			seq.Content = append(seq.Content, item)
		}
		return seq, nil
	case fd.IsMap():
		keys := make([]protoreflect.MapKey, 0, v.Map().Len())
		v.Map().Range(func(k protoreflect.MapKey, _ protoreflect.Value) bool {
			keys = append(keys, k)
			return true
		})
		slices.SortFunc(keys, func(a, b protoreflect.MapKey) int { return strings.Compare(a.String(), b.String()) })
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, k := range keys {
			value, err := scalarYAML(fd.MapValue().Kind(), fd.MapValue(), v.Map().Get(k))
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, stringYAML(k.String()), value)
		}
		return node, nil
	default:
		return scalarYAML(fd.Kind(), fd, v)
	}
}

func scalarYAML(kind protoreflect.Kind, fd protoreflect.FieldDescriptor, v protoreflect.Value) (*yaml.Node, error) {
	switch kind {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return messageYAML(v.Message())
	case protoreflect.BoolKind:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v.Bool())}, nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(v.Int(), 10)}, nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatUint(v.Uint(), 10)}, nil
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("non-finite number")
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(f, 'g', -1, 64)}, nil
	case protoreflect.StringKind:
		return stringYAML(v.String()), nil
	case protoreflect.BytesKind:
		return quotedYAML(base64.StdEncoding.EncodeToString(v.Bytes())), nil
	case protoreflect.EnumKind:
		ev := fd.Enum().Values().ByNumber(v.Enum())
		if ev == nil {
			return nil, fmt.Errorf("unknown enum value %d", v.Enum())
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: string(ev.Name())}, nil
	}
	return nil, fmt.Errorf("unsupported field kind %s", kind)
}

func jsonYAML(v any) (*yaml.Node, error) {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, k := range keys {
			value, err := jsonYAML(t[k])
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, stringYAML(k), value)
		}
		return node, nil
	case []any:
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, item := range t {
			value, err := jsonYAML(item)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, value)
		}
		return node, nil
	case string:
		return stringYAML(t), nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(t)}, nil
	case float64:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: strconv.FormatFloat(t, 'g', -1, 64)}, nil
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
	return nil, fmt.Errorf("unsupported JSON value %T", v)
}

// Bare identifiers (filter names, cluster names, header names without
// dashes) stay plain; every other string is double-quoted so YAML can never
// read it as a number, boolean, null or another type.
var plainIdentifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)

func stringYAML(s string) *yaml.Node {
	switch strings.ToLower(s) {
	case "y", "n", "yes", "no", "true", "false", "on", "off", "null":
		return quotedYAML(s)
	}
	if plainIdentifier.MatchString(s) {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	}
	return quotedYAML(s)
}

func quotedYAML(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: s}
}

func plainKeyYAML(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}
