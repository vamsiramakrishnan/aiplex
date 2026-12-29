package api

import (
	"errors"
	"testing"
)

// The check before dispatch reuses what the check at admission found only for the
// same binding and the same bytes; anything else is checked again.
func TestTextCheckIsReusedOnlyForTheSameBindingAndBytes(t *testing.T) {
	runs := 0
	check := func(output int64, err error) func() (int64, error) {
		return func() (int64, error) { runs++; return output, err }
	}
	binding := QuotaBinding{ID: "b", Profile: quotaProfileGemini, Model: "m"}
	body := []byte(`{"contents":[]}`)
	c := new(quotaTextCheck)
	if out, err := c.run(binding, body, check(7, nil)); out != 7 || err != nil || runs != 1 {
		t.Fatalf("first run: %d %v after %d runs", out, err, runs)
	}
	if out, err := c.run(binding, body, check(99, nil)); out != 7 || err != nil || runs != 1 {
		t.Fatalf("same binding and bytes: %d %v after %d runs", out, err, runs)
	}
	changed := []byte(`{"contents":[1]}`)
	if out, _ := c.run(binding, changed, check(8, nil)); out != 8 || runs != 2 {
		t.Fatalf("changed bytes: %d after %d runs", out, runs)
	}
	body[0] = ' ' // the same slice, changed in place
	if out, _ := c.run(binding, changed, check(9, nil)); out != 8 || runs != 2 {
		t.Fatalf("unchanged bytes: %d after %d runs", out, runs)
	}
	other := binding
	other.Model = "n"
	if out, _ := c.run(other, changed, check(10, nil)); out != 10 || runs != 3 {
		t.Fatalf("another binding: %d after %d runs", out, runs)
	}
	refused := errors.New("outside the profile")
	c = new(quotaTextCheck)
	if _, err := c.run(binding, body, check(0, refused)); !errors.Is(err, refused) {
		t.Fatalf("refusal: %v", err)
	}
	if _, err := c.run(binding, body, check(1, nil)); !errors.Is(err, refused) || runs != 4 {
		t.Fatalf("a refusal is remembered like a result: %v after %d runs", err, runs)
	}
	var none *quotaTextCheck
	if out, _ := none.run(binding, body, check(11, nil)); out != 11 || runs != 5 {
		t.Fatalf("without a memo: %d after %d runs", out, runs)
	}
}
