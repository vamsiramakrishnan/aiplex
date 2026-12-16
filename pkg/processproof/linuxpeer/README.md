# Attribute a Linux request to its sender

Use this adapter when the **approved native executable itself** can submit
HTTP to the endpoint broker. It requires a cooperative client. Stock
Antigravity traffic over TCP stays outside this adapter. A generic forwarding
helper would prove only the helper's identity.

## Use the broker with Go's HTTP client

Compile the adapter into the approved application. Set the endpoint to the
exact HTTPS authority configured by the administrator. Use the existing
Google bearer token for native egress or the AIPlex user credential for a
managed route. Keep credentials in memory.

```go
// Imports: context, io, net/http, time and
// github.com/vamsiramakrishnan/aiplex/pkg/processproof/linuxpeer.
func fetchLicenses(ctx context.Context, token string, out io.Writer) (int, error) {
    client := &http.Client{
        Transport: linuxpeer.Transport{SocketPath: "/run/aiplex-broker.sock"},
        Timeout:   30 * time.Second,
    }
    req, err := http.NewRequestWithContext(ctx, http.MethodGet,
        "https://businessaicode.googleapis.com/v1beta:fetchLicenses", nil)
    if err != nil {
        return 0, err
    }
    req.Header.Set("Authorization", "Bearer "+token)
    response, err := client.Do(req)
    if err != nil {
        return 0, err
    }
    defer response.Body.Close()
    _, err = io.Copy(out, response.Body)
    return response.StatusCode, err
}
```

The transport requires a root-owned Unix packet socket with mode `0660` and
a dedicated group. Each directory on its absolute path must be root-owned
without group or other write permission. Symlinks are refused. It checks
the connected peer's root UID before sending the request. Missing broker,
HTTP URLs, redirects, caller-supplied identity headers and unsupported frames
fail closed. The broker pins the destination and establishes TLS. The client
never consults proxy environment variables or falls back to a direct route.

Use GET or a JSON POST, with only Authorization, Accept, Content-Type,
User-Agent and X-Goog-Api-Client headers. The transport sets Host and request
length. For streams, choose a deadline covering the entire response. Cancel
the request context or close the response body to interrupt the local read.
An already dispatched provider request can still incur charges.

## Wire protocol

Low-level callers using `Send` must verify the socket and server independently.
Supply the complete HTTP/1.1 request in origin form with exact Host, bearer
credential, content length if needed and body.

The broker calls `linuxpeer.Receive(conn, assignedUID, approvedDigests)` with
a deadline, then passes the returned bytes and measured digest to the
[forwarder](../broker/). Reject errors before signing. Keep credentials,
headers, responses and prompts out of logs.

The broker sends a fresh 32-byte challenge after checking the executable.
The client returns that challenge followed by one HTTP request of at most
128 KiB in a **single packet**. The server writes the HTTP response in packets
of at most 128 KiB each, then closes the connection. A direct short read on
a packet socket discards the unread tail. `ResponseReader` preserves it.
Allow socket buffers large enough for the request plus challenge and overhead.

## Deployment requirements

- Require Linux with `SO_PEERPIDFD` (upstream 6.5+), readable procfs, and a
  trusted broker in the same user, PID and mount namespaces as the process.
  A service with a private mount namespace will reject clients outside it.
- Provision root-owned executables from verified signed packages on trusted
  storage. Pin each approved executable's lowercase SHA-256. Restrict writes
  to administrators. The adapter checks the running file's digest and
  ownership. The package approval process must validate vendor signatures.
- Bind the expected UID to the enrollment. The adapter checks the connection
  and message credentials, including the peer PID, plus the process's real,
  effective, saved and filesystem IDs. It rejects descriptor transfers,
  truncation and mismatched credentials. It holds the executable open,
  checks its identity and metadata again after receiving the request, and
  checks process liveness with the kernel's peer pidfd.
- Enforce runtime integrity separately. These checks sample process state.
  They cannot establish continuous execution between samples or prevent
  process injection, untrusted plugins, abuse of an approved client, or a
  compromised privileged broker. The operating system must protect the
  executable, its loaded code and the broker. Direct provider routes need
  separate network enforcement.

Run `go test -race ./pkg/processproof/linuxpeer` on Linux. Tests use synthetic
child processes, connected socket pairs and the test binary's own owner as a
fixture. No test requires cloud access or a live model.
