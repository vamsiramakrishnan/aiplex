package fragment

import "github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"

type (
	TOMLFragment     = harnessfragment.TOMLFragment
	CodexTokenHelper = harnessfragment.CodexTokenHelper
	CodexGateway     = harnessfragment.CodexGateway
)

func RenderCodexGateway(c CodexGateway) (TOMLFragment, error) {
	return harnessfragment.RenderCodexGateway(c)
}

// TOMLString quotes a TOML basic string without JSON's unsupported escapes.
func TOMLString(s string) string {
	return harnessfragment.TOMLString(s)
}
