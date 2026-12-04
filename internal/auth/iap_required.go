package auth

import (
	"fmt"
	"strings"
)

const googleIAPIssuer = "https://cloud.google.com/iap"

// RequiresIAPAssertion reports an operator-selected mandatory edge boundary.
// Accepting IAP as one identity source does not otherwise require that edge.
func (v *WIFValidator) RequiresIAPAssertion() bool {
	return v != nil && v.requiredIAPAudience != ""
}

func (v *WIFValidator) validateRequiredIAPSource() error {
	if v.requiredIAPAudience != strings.TrimSpace(v.requiredIAPAudience) || strings.ContainsAny(v.requiredIAPAudience, " \r\n\t") {
		return fmt.Errorf("required IAP audience must be exact")
	}
	for _, source := range v.sources {
		if source.Issuer == googleIAPIssuer && source.Audience == v.requiredIAPAudience && source.Verifier != nil && source.IsWorkforce {
			v.acceptIAPHeader = true
			return nil
		}
	}
	return fmt.Errorf("required IAP assertion needs an explicit workforce IAP source with the exact audience")
}
