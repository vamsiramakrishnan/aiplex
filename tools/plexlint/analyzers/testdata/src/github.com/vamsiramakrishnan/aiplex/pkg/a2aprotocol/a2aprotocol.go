// Package a2aprotocol declares task ownership binding for analyzer tests.
package a2aprotocol

type TaskOwnershipStore interface{ Bind(owner string) error }
