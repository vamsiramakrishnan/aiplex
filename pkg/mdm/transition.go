package mdm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// A transition packages the approved baseline with the desired enrollment so
// unattended installers and detection scripts agree about retired paths.
type transition struct {
	Version  string          `json:"version"`
	Desired  json.RawMessage `json:"desired"`
	Previous json.RawMessage `json:"previous"`
}

func devicePayload(req Request, artifacts []Artifact) string {
	desired := enrollmentFor(req, artifacts)
	if req.PreviousEnrollment == nil {
		return mustJSON(desired)
	}
	return mustJSON(transition{Version: "transition-v1", Desired: json.RawMessage(mustJSON(desired)), Previous: json.RawMessage(mustJSON(req.PreviousEnrollment))})
}

func DecodeDevicePayload(r io.Reader) (Enrollment, *Enrollment, error) {
	var empty Enrollment
	const limit = 3 * maxEnrollmentBytes
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(raw) > limit {
		return empty, nil, errors.New("cannot read bounded device enrollment")
	}
	var header struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(raw, &header) != nil {
		return empty, nil, errors.New("invalid device enrollment JSON")
	}
	if header.Version != "transition-v1" {
		e, err := DecodeEnrollment(bytes.NewReader(raw))
		return e, nil, err
	}
	var t transition
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&t); err != nil {
		return empty, nil, errors.New("invalid enrollment transition")
	}
	e, err := DecodeEnrollment(bytes.NewReader(t.Desired))
	if err != nil {
		return empty, nil, err
	}
	previous, err := DecodeEnrollment(bytes.NewReader(t.Previous))
	if err != nil {
		return empty, nil, err
	}
	if e.OS != previous.OS {
		return empty, nil, errors.New("transition enrollments must target the same OS")
	}
	return e, &previous, nil
}
