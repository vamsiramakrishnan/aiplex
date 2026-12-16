# Use a dedicated Linux device signing service

Provision a unique P-256 device key in a managed service that implements
the SSH agent signing protocol. Enroll its public key with the
[enrollment command](../../../cmd/aiplex-broker-enroll/README.md).
Keep the signing service and device key exclusive to the broker. Disable
agent forwarding. Never reuse a developer's login agent or the Cloud KMS
enrollment key.

- Configure an absolute Unix stream socket such as
  `/run/aiplex-device/key.sock`. Use UID 0 for the service, socket and every
  parent directory. Set the socket to `0600` and its directory to `0700`.
  Reject symlinks and group or other writes on the entire path.
- Require ordinary `ecdsa-sha2-nistp256` signatures. SSH security-key
  signatures (`sk-ecdsa-*`) have a different wire format. The broker sends
  the JWS signing input, including identity and request digests. Keep these
  bytes out of logs.
- Every signature gets a fresh connection with a two-second deadline or
  the caller's earlier deadline. The adapter verifies the peer UID and
  signature against the enrolled key. Missing keys, timeouts and invalid
  responses stop dispatch.

Socket permissions and peer credentials establish local service identity.
The operator must verify non-exportability, hardware backing and service
isolation separately. The adapter cannot detect forwarding by a trusted
root service. `go test -race ./pkg/processproof/agentkey` exercises an
in-memory agent, local kernel peer credentials and synthetic path metadata.
