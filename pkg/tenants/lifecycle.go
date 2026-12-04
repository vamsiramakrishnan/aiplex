package tenants

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// Lifecycle error codes are transport-independent. Hosts choose the appropriate
// HTTP, RPC or CLI representation without exposing the underlying store error.
const (
	CodeRequired      = "TENANT_REQUIRED"
	CodeNotRegistered = "TENANT_NOT_REGISTERED"
	CodeSuspended     = "TENANT_SUSPENDED"
	CodeChanged       = "TENANT_CHANGED"
	CodeUnavailable   = "TENANT_UNAVAILABLE"
)

// Error is a failed lifecycle authorization. Error returns only a stable public
// message; Unwrap preserves the internal cause for cancellation and diagnostics.
type Error struct {
	Code  string
	cause error
}

func (e *Error) Error() string {
	if e == nil {
		return "tenant directory is unavailable"
	}
	switch e.Code {
	case CodeRequired:
		return "a valid verified tenant is required"
	case CodeNotRegistered:
		return "tenant is not registered"
	case CodeSuspended:
		return "tenant is suspended"
	case CodeChanged:
		return "tenant directory changed; start a new request"
	default:
		return "tenant directory is unavailable"
	}
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// RecordReader is the authoritative directory read needed by the lifecycle gate.
// Implementations must not return a positively cached lifecycle decision.
type RecordReader interface {
	Get(context.Context, string, string, string) (resources.Record, error)
}

type Config struct {
	// HomeTenantID is trusted deployment configuration, never a request claim.
	// When registration is optional, only this tenant may have no directory entry.
	HomeTenantID string
	// RequireRegistered also requires an active directory entry for the home
	// tenant. It does not create entries or grant tenant-management authority.
	RequireRegistered bool
}

// Gate checks directory state at admission and immediately before dispatch.
// It has no decision cache and does not cancel already dispatched work. Hosts
// must prevent deletion of the configured home tenant while compatibility mode
// permits its initial absence; Get cannot distinguish absence from a tombstone.
type Gate struct {
	reader RecordReader
	config Config
}

// Admission pins a lifecycle revision to the gate and verified tenant that
// issued it. Its zero value cannot authorize dispatch. It is an in-process proof,
// not a serializable credential or a claim accepted from a caller.
type Admission struct {
	issuer     *Gate
	tenantID   string
	revision   uint64
	registered bool
}

func (a Admission) TenantID() string { return a.tenantID }
func (a Admission) Revision() uint64 { return a.revision }
func (a Admission) Registered() bool { return a.registered }

func NewGate(reader RecordReader, config Config) (*Gate, error) {
	if nilReader(reader) {
		return nil, fmt.Errorf("tenant lifecycle gate requires an authoritative directory reader")
	}
	if config.HomeTenantID != "" && !ValidID(config.HomeTenantID) {
		return nil, fmt.Errorf("tenant lifecycle gate requires a canonical home tenant id")
	}
	return &Gate{reader: reader, config: config}, nil
}

func nilReader(reader RecordReader) bool {
	if reader == nil {
		return true
	}
	switch v := reflect.ValueOf(reader); v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	}
	return false
}

// Admit performs one authoritative read for a valid tenant. Unknown foreign
// tenants, suspended tenants and unverifiable directory records are refused.
func (g *Gate) Admit(ctx context.Context, tenantID string) (Admission, error) {
	return g.read(ctx, tenantID)
}

// Recheck performs a fresh authoritative read and requires the exact admitted
// revision. Suspension followed by reactivation cannot revive an older request.
// Any directory edit conservatively requires a new admission, even when the edit
// only changes metadata. Call this at each actual dispatch or retry boundary.
func (g *Gate) Recheck(ctx context.Context, tenantID string, prior Admission) error {
	if !ValidID(tenantID) {
		return &Error{Code: CodeRequired}
	}
	if g == nil {
		return &Error{Code: CodeUnavailable}
	}
	if prior.issuer != g || prior.tenantID != tenantID {
		return &Error{Code: CodeChanged}
	}
	current, err := g.read(ctx, tenantID)
	if err != nil {
		return err
	}
	if current.revision != prior.revision || current.registered != prior.registered {
		return &Error{Code: CodeChanged}
	}
	return nil
}

func (g *Gate) read(ctx context.Context, tenantID string) (Admission, error) {
	if !ValidID(tenantID) {
		return Admission{}, &Error{Code: CodeRequired}
	}
	if g == nil || nilReader(g.reader) || ctx == nil {
		return Admission{}, &Error{Code: CodeUnavailable}
	}
	if err := ctx.Err(); err != nil {
		return Admission{}, &Error{Code: CodeUnavailable, cause: err}
	}
	record, err := g.reader.Get(ctx, PlatformNamespace, Kind, tenantID)
	// A misbehaving or slow reader must not turn a cancelled operation into an
	// authorization merely because it returned a record after the deadline.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Admission{}, &Error{Code: CodeUnavailable, cause: ctxErr}
	}
	if errors.Is(err, resources.ErrNotFound) {
		if !g.config.RequireRegistered && tenantID == g.config.HomeTenantID {
			return Admission{issuer: g, tenantID: tenantID}, nil
		}
		return Admission{}, &Error{Code: CodeNotRegistered}
	}
	if err != nil {
		return Admission{}, &Error{Code: CodeUnavailable, cause: err}
	}
	spec, err := DecodeRecord(record, tenantID)
	if err != nil {
		return Admission{}, err
	}
	if spec.Status == StatusSuspended {
		return Admission{}, &Error{Code: CodeSuspended}
	}
	return Admission{issuer: g, tenantID: tenantID, revision: record.Revision, registered: true}, nil
}

// DecodeRecord validates one authoritative directory record without authorizing
// execution. Administrative readers may display a valid suspended record; Gate
// independently requires active status. No missing or malformed status acquires
// the active default used when an administrator creates a specification.
func DecodeRecord(record resources.Record, tenantID string) (Spec, error) {
	if !ValidID(tenantID) || record.TenantID != PlatformNamespace || record.Kind != Kind || record.ID != tenantID || record.Revision == 0 || record.Revision > uint64(resources.MaxRevision) {
		return Spec{}, &Error{Code: CodeUnavailable}
	}
	if err := record.Validate(); err != nil {
		return Spec{}, &Error{Code: CodeUnavailable, cause: err}
	}
	spec, err := decodeLifecycleSpec(record.Spec)
	if err != nil {
		return Spec{}, &Error{Code: CodeUnavailable, cause: err}
	}
	// The stored identity must match before normalization, and status must be
	// explicit. Spec.Validate's write-time active default is not read authority.
	if spec.ID != tenantID || spec.Status == "" {
		return Spec{}, &Error{Code: CodeUnavailable}
	}
	if err := spec.Validate(); err != nil {
		return Spec{}, &Error{Code: CodeUnavailable, cause: err}
	}
	return spec, nil
}

var lifecycleFields = func() map[string]bool {
	fields := make(map[string]bool)
	typ := reflect.TypeFor[Spec]()
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields[name] = true
		}
	}
	return fields
}()

// Decode only the canonical schema, rejecting duplicate keys and case-folded
// aliases before encoding/json can collapse ambiguous lifecycle fields.
func decodeLifecycleSpec(raw []byte) (Spec, error) {
	if !utf8.Valid(raw) {
		return Spec{}, fmt.Errorf("tenant specification must be valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := lifecycleJSONValue(decoder, 0); err != nil {
		return Spec{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Spec{}, fmt.Errorf("tenant specification has trailing JSON")
	}
	var spec Spec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return Spec{}, err
	}
	return spec, nil
}

func lifecycleJSONValue(decoder *json.Decoder, depth int) error {
	if depth > 8 {
		return fmt.Errorf("tenant specification exceeds schema depth")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if depth == 0 && token != json.Delim('{') {
		return fmt.Errorf("tenant specification must be an object")
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] || (depth == 0 && !lifecycleFields[name]) {
				return fmt.Errorf("tenant specification has an unknown or duplicate field")
			}
			seen[name] = true
			if err := lifecycleJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return fmt.Errorf("invalid tenant specification object")
		}
	case json.Delim('['):
		for decoder.More() {
			if err := lifecycleJSONValue(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return fmt.Errorf("invalid tenant specification array")
		}
	case json.Delim('}'), json.Delim(']'):
		return fmt.Errorf("invalid tenant specification delimiter")
	}
	return nil
}
