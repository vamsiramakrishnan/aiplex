package resources

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// Revision is bounded by the signed storage representation shared by SQL and
// Firestore. Zero means an absent live object, never an existing revision.
type Revision uint64

const MaxRevision Revision = math.MaxInt64

var ErrInvalidPrecondition = errors.New("one exact strong revision is required")

type Precondition struct{ revision Revision }

func MustNotExist() Precondition { return Precondition{} }
func MatchRevision(revision Revision) (Precondition, error) {
	if revision == 0 || revision > MaxRevision {
		return Precondition{}, ErrInvalidPrecondition
	}
	return Precondition{revision: revision}, nil
}
func (p Precondition) ExpectedRevision() uint64      { return uint64(p.revision) }
func (p Precondition) IsCreateOnly() bool            { return p.revision == 0 }
func (p Precondition) Matches(current Revision) bool { return p.revision == current }

// ParseIfMatch accepts one exact canonical revision, with optional strong ETag
// quotes. Missing headers and explicit zero retain the create-only contract.
// Empty, weak, wildcard, list and duplicate values are rejected.
func ParseIfMatch(values []string) (Precondition, error) {
	if len(values) == 0 {
		return MustNotExist(), nil
	}
	if len(values) != 1 {
		return Precondition{}, ErrInvalidPrecondition
	}
	raw := values[0]
	if len(raw) >= 2 && strings.HasPrefix(raw, "\"") && strings.HasSuffix(raw, "\"") {
		raw = raw[1 : len(raw)-1]
	}
	n, err := strconv.ParseUint(raw, 10, 63)
	if err != nil || strconv.FormatUint(n, 10) != raw {
		return Precondition{}, ErrInvalidPrecondition
	}
	if n == 0 {
		return MustNotExist(), nil
	}
	return MatchRevision(Revision(n))
}

// GenerationFence protects dependency validation across configuration objects.
// It is deliberately separate from a single object's revision precondition.
type GenerationFence struct {
	generation int64
	bootstrap  bool
}

func MatchGeneration(generation int64) (GenerationFence, error) {
	if generation < 0 {
		return GenerationFence{}, ErrInvalidPrecondition
	}
	return GenerationFence{generation: generation}, nil
}
func BootstrapGeneration() GenerationFence { return GenerationFence{bootstrap: true} }

// ParseGeneration preserves the storage compatibility sentinel -1 only at the
// adapter boundary; new orchestration code can use the explicit constructors.
func ParseGeneration(expected int64) (GenerationFence, error) {
	if expected == -1 {
		return BootstrapGeneration(), nil
	}
	return MatchGeneration(expected)
}
func (f GenerationFence) ExpectedGeneration() int64 {
	if f.bootstrap {
		return -1
	}
	return f.generation
}
func (f GenerationFence) Matches(current int64) bool { return f.bootstrap || current == f.generation }
