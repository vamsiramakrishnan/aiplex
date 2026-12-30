package modelapi

import "testing"

// providerDescriptorForBench returns a valid OpenAI chat surface used by the
// validation benchmark.
func providerSurfaceForBench(t testing.TB) Surface {
	t.Helper()
	op, ok := providerOperation(ProviderOpenAI, "openai.v1.chat-completions")
	if !ok {
		t.Fatal("openai.v1.chat-completions is not in the catalog")
	}
	return Surface{
		ID:         "openai-main",
		Protocol:   ProtocolOpenAIChat,
		Origin:     "https://api.openai.com",
		Provider:   &Provider{ID: ProviderOpenAI},
		Models:     []string{"gpt-4o"},
		Operations: []Operation{op.op},
	}
}

func TestProviderByIDOwnsItsSlices(t *testing.T) {
	first, ok := ProviderByID(ProviderOpenAI)
	if !ok {
		t.Fatal("openai provider missing")
	}
	wantProtocols := append([]string(nil), first.Protocols...)
	wantSchemes := append([]CredentialScheme(nil), first.CredentialSchemes...)
	wantPath := first.Operations[0].Path
	wantID := first.Operations[0].ID

	// Mutate every slice and an Operation field a caller can reach.
	first.Protocols[0] = "tampered"
	first.CredentialSchemes[0] = SchemeNone
	first.Operations[0].Path = "/tampered"
	first.Operations[0].ID = "tampered"
	first.Operations = append(first.Operations, Operation{ID: "extra"})

	second, ok := ProviderByID(ProviderOpenAI)
	if !ok {
		t.Fatal("openai provider missing on second call")
	}
	if len(second.Protocols) != len(wantProtocols) || second.Protocols[0] != wantProtocols[0] {
		t.Fatalf("protocols changed by caller: got %v want %v", second.Protocols, wantProtocols)
	}
	if len(second.CredentialSchemes) != len(wantSchemes) || second.CredentialSchemes[0] != wantSchemes[0] {
		t.Fatalf("credential schemes changed by caller: got %v want %v", second.CredentialSchemes, wantSchemes)
	}
	if second.Operations[0].Path != wantPath || second.Operations[0].ID != wantID {
		t.Fatalf("operation changed by caller: got %+v", second.Operations[0])
	}
	for _, o := range second.Operations {
		if o.ID == "extra" {
			t.Fatal("operation appended by caller leaked into the next result")
		}
	}

	// ProviderOperations and Providers hand out the same protection.
	ops := ProviderOperations(ProviderOpenAI)
	ops[0].Path = "/tampered"
	if ProviderOperations(ProviderOpenAI)[0].Path == "/tampered" {
		t.Fatal("ProviderOperations result shares storage with the catalog")
	}
}

func TestProviderOperationLookupUnaffectedByCallers(t *testing.T) {
	d, _ := ProviderByID(ProviderBedrock)
	d.Operations[0].Path = "/tampered"
	if got := UsageFormat(ProviderBedrock, d.Operations[0].ID); got == "" {
		t.Fatal("usage format lost after caller mutation")
	}
	if p, _ := providerOperation(ProviderBedrock, d.Operations[0].ID); p.op.Path == "/tampered" {
		t.Fatal("catalog operation mutated through a descriptor")
	}
}

func BenchmarkProviderByID(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := ProviderByID(ProviderOpenAI); !ok {
			b.Fatal("openai provider missing")
		}
	}
}

func BenchmarkSurfaceValidateProvider(b *testing.B) {
	s := providerSurfaceForBench(b)
	if err := s.validateProvider(); err != nil {
		b.Fatalf("surface invalid: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := s.validateProvider(); err != nil {
			b.Fatal(err)
		}
	}
}
