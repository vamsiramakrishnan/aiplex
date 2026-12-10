package main

func init() {
	operations = append(operations, trustConsentMemPlexOperations()...)
}

func trustConsentMemPlexOperations() []operation {
	return []operation{
		// Verifiable audit chain checkpoints.
		{ID: "getAuditCheckpoint", Method: "get", Path: "/api/v1/audit/checkpoint", Access: "operator", Response: "AuditCheckpoint", Go: "GetAuditCheckpoint", Python: "get_audit_checkpoint", TypeScript: "getAuditCheckpoint"},

		// Just-in-Time step-up approvals.
		{ID: "listApprovals", Method: "get", Path: "/api/v1/approvals", Access: "authenticated", Response: "ApprovalListResponse", Go: "ListApprovals", Python: "list_approvals", TypeScript: "listApprovals", Query: []string{"status", "principal_id", "plane", "limit"}},
		{ID: "getApproval", Method: "get", Path: "/api/v1/approvals/{id}", Access: "authenticated", Response: "ApprovalRequest", Go: "GetApproval", Python: "get_approval", TypeScript: "getApproval"},
		{ID: "approveRequest", Method: "post", Path: "/api/v1/approvals/{id}/approve", Access: "authenticated", Request: "ApprovalDecisionRequest", Response: "ApprovalRequest", Go: "ApproveRequest", Python: "approve_request", TypeScript: "approveRequest"},
		{ID: "denyRequest", Method: "post", Path: "/api/v1/approvals/{id}/deny", Access: "authenticated", Request: "ApprovalDecisionRequest", Response: "ApprovalRequest", Go: "DenyRequest", Python: "deny_request", TypeScript: "denyRequest"},
		{ID: "revokeApproval", Method: "post", Path: "/api/v1/approvals/{id}/revoke", Access: "authenticated", Request: "ApprovalDecisionRequest", Response: "ApprovalRequest", Go: "RevokeApproval", Python: "revoke_approval", TypeScript: "revokeApproval"},

		// Governed MemPlex namespaces and entries.
		{ID: "listMemoryNamespaces", Method: "get", Path: "/api/v1/memory/namespaces", Access: "authenticated", Response: "MemoryNamespaceListResponse", Go: "ListMemoryNamespaces", Python: "list_memory_namespaces", TypeScript: "listMemoryNamespaces", Query: []string{"owner_principal_id", "owner_group", "visibility", "tags", "q"}},
		{ID: "createMemoryNamespace", Method: "post", Path: "/api/v1/memory/namespaces", Access: "authenticated", Request: "CreateMemoryNamespaceRequest", Response: "MemoryNamespace", Go: "CreateMemoryNamespace", Python: "create_memory_namespace", TypeScript: "createMemoryNamespace", Success: "201"},
		{ID: "getMemoryNamespace", Method: "get", Path: "/api/v1/memory/namespaces/{id}", Access: "authenticated", Response: "MemoryNamespace", Go: "GetMemoryNamespace", Python: "get_memory_namespace", TypeScript: "getMemoryNamespace"},
		{ID: "updateMemoryNamespace", Method: "put", Path: "/api/v1/memory/namespaces/{id}", Access: "authenticated", Request: "UpdateMemoryNamespaceRequest", Response: "MemoryNamespace", Go: "UpdateMemoryNamespace", Python: "update_memory_namespace", TypeScript: "updateMemoryNamespace", IfMatch: ifMatchCreateOrReplace},
		{ID: "updateMemoryNamespaceShares", Method: "put", Path: "/api/v1/memory/namespaces/{id}/shares", Access: "authenticated", Request: "UpdateMemorySharesRequest", Response: "MemoryNamespace", Go: "UpdateMemoryNamespaceShares", Python: "update_memory_namespace_shares", TypeScript: "updateMemoryNamespaceShares", IfMatch: ifMatchCreateOrReplace},
		{ID: "deleteMemoryNamespace", Method: "delete", Path: "/api/v1/memory/namespaces/{id}", Access: "authenticated", Go: "DeleteMemoryNamespace", Python: "delete_memory_namespace", TypeScript: "deleteMemoryNamespace", IfMatch: ifMatchCreateOrReplace},
		{ID: "listMemoryEntries", Method: "get", Path: "/api/v1/memory/namespaces/{id}/entries", Access: "authenticated", Response: "MemoryEntriesPage", Go: "ListMemoryEntries", Python: "list_memory_entries", TypeScript: "listMemoryEntries", Query: []string{"prefix", "tag", "tags", "limit", "cursor"}},
		{ID: "getMemoryEntry", Method: "get", Path: "/api/v1/memory/namespaces/{id}/entries/{key}", Access: "authenticated", Response: "MemoryEntry", Go: "GetMemoryEntry", Python: "get_memory_entry", TypeScript: "getMemoryEntry"},
		{ID: "putMemoryEntry", Method: "put", Path: "/api/v1/memory/namespaces/{id}/entries/{key}", Access: "authenticated", Request: "PutMemoryEntryRequest", Response: "MemoryEntry", Go: "PutMemoryEntry", Python: "put_memory_entry", TypeScript: "putMemoryEntry", IfMatch: ifMatchCreateOrReplace},
		{ID: "deleteMemoryEntry", Method: "delete", Path: "/api/v1/memory/namespaces/{id}/entries/{key}", Access: "authenticated", Go: "DeleteMemoryEntry", Python: "delete_memory_entry", TypeScript: "deleteMemoryEntry", IfMatch: ifMatchCreateOrReplace},
		{ID: "searchMemory", Method: "post", Path: "/api/v1/memory/namespaces/{id}/search", Access: "authenticated", Request: "SearchMemoryRequest", Response: "SearchMemoryResponse", Go: "SearchMemory", Python: "search_memory", TypeScript: "searchMemory"},

		// Signed workspace snapshot and sandbox posture attestations.
		{ID: "createAttestation", Method: "post", Path: "/api/v1/attestations", Access: "authenticated", Request: "CreateAttestationRequest", Response: "WorkspaceAttestation", Go: "CreateAttestation", Python: "create_attestation", TypeScript: "createAttestation", Success: "201"},
		{ID: "listAttestations", Method: "get", Path: "/api/v1/attestations", Access: "authenticated", Response: "AttestationListResponse", Go: "ListAttestations", Python: "list_attestations", TypeScript: "listAttestations", Query: []string{"run_id", "request_id", "actor_id", "principal_id", "limit"}},
		{ID: "getAttestation", Method: "get", Path: "/api/v1/attestations/{id}", Access: "authenticated", Response: "WorkspaceAttestation", Go: "GetAttestation", Python: "get_attestation", TypeScript: "getAttestation"},
	}
}
