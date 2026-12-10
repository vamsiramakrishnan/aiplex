package main

import (
	"reflect"

	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func addTrustTypes(types map[string]reflect.Type) {
	types["AuditCheckpoint"] = reflect.TypeFor[sdk.AuditCheckpoint]()

	types["ApprovalRequest"] = reflect.TypeFor[sdk.ApprovalRequest]()
	types["ApprovalListResponse"] = reflect.TypeFor[sdk.ApprovalListResponse]()
	types["ApprovalDecisionRequest"] = reflect.TypeFor[sdk.ApprovalDecisionRequest]()

	types["MemoryNamespace"] = reflect.TypeFor[sdk.MemoryNamespace]()
	types["MemoryNamespaceListResponse"] = reflect.TypeFor[sdk.MemoryNamespaceListResponse]()
	types["CreateMemoryNamespaceRequest"] = reflect.TypeFor[sdk.CreateMemoryNamespaceRequest]()
	types["UpdateMemoryNamespaceRequest"] = reflect.TypeFor[sdk.UpdateMemoryNamespaceInput]()
	types["UpdateMemorySharesRequest"] = reflect.TypeFor[sdk.UpdateMemorySharesRequest]()
	types["MemoryEntry"] = reflect.TypeFor[sdk.MemoryEntry]()
	types["MemoryEntriesPage"] = reflect.TypeFor[sdk.MemoryEntriesPage]()
	types["PutMemoryEntryRequest"] = reflect.TypeFor[sdk.PutMemoryEntryRequest]()
	types["SearchMemoryRequest"] = reflect.TypeFor[sdk.SearchMemoryRequest]()
	types["SearchMemoryResponse"] = reflect.TypeFor[sdk.SearchMemoryResponse]()

	types["WorkspaceAttestation"] = reflect.TypeFor[sdk.WorkspaceAttestation]()
	types["CreateAttestationRequest"] = reflect.TypeFor[sdk.CreateAttestationRequest]()
	types["AttestationListResponse"] = reflect.TypeFor[sdk.AttestationListResponse]()
}
