# Enroll a workstation with Cloud KMS

Sign one approved user and device assignment from a trusted administrator job. The broker then signs requests locally with the device key. Cloud KMS sees one SHA-256 digest per enrollment or renewal and stays out of the model request path.

## Prepare the issuer

1. Use a dedicated Cloud KMS `ASYMMETRIC_SIGN` key with algorithm `EC_SIGN_P256_SHA256`. Choose HSM protection if your policy requires it.
2. Grant the enrollment job [`roles/cloudkms.signer`](https://cloud.google.com/iam/docs/roles-permissions/cloudkms#cloudkms.signer) on the dedicated **CryptoKey**. IAM grants apply at the key level. The command pins a numbered version and verifies the signature locally. Keep key administration and public-key distribution separate.
3. Use Application Default Credentials, such as [Workload Identity Federation for GKE](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity), on the job. Keep this role off workstations, proxies and the AIPlex API.
4. Have the key administrator export and independently verify the public pin. Set `enrollment_keys.regional-7` on the broker and every verifier to the contents of `issuer.spki`. Using a new version requires its own verified pin and key ID.

```sh
gcloud kms keys versions get-public-key 7 \
  --project=example-prod --location=us-central1 --keyring=engineering \
  --key=broker --output-file=issuer.pem
openssl pkey -pubin -in issuer.pem -outform DER | openssl base64 -A > issuer.spki
```

## Issue a credential

Build on a trusted machine from the repository root.

```sh
go build -o bin/aiplex-broker-enroll ./cmd/aiplex-broker-enroll
```

Verify the device's enrollment, proof of possession, key protection and user assignment through your enterprise provisioning system first. Construct `assignment.json` from that evidence. This command trusts the administrator's input. Never automatically sign JSON submitted by a workstation.

```json
{
  "issuer": "https://enroll.example.com",
  "audience": "production-baic",
  "device_id": "managed-device-42",
  "tenant_id": "engineering",
  "principal_id": "user-42",
  "public_key": "<device P-256 public key in standard base64 DER SPKI>"
}
```

Set `principal_id` to the verified human AIPlex principal and `tenant_id` to their verified tenant. Include `actor_id` only for a verified delegated identity. The issuer and audience must match the [process verifier](../../docs/business-ai-code-process-verification.md).

When the API sets `require_fleet_enrollment` to `true`, use the existing Fleet device record in that tenant. Copy `spec.id` into `device_id` and `spec.enrollment_id` into an additional `fleet_enrollment_id` field. Keep the human principal in `principal_id`. Providing `fleet_enrollment_id` also opts the credential into live Fleet checks when the setting is optional. After Fleet re-enrollment, sign a new assignment with the current enrollment ID.

```sh
bin/aiplex-broker-enroll \
  -key-version projects/example-prod/locations/us-central1/keyRings/engineering/cryptoKeys/broker/cryptoKeyVersions/7 \
  -issuer-key issuer.spki -kid regional-7 \
  -enrollment assignment.json -ttl 1h -out device-42.jwt
```

Use a private directory with hard-link support. The command creates a new file with mode 0600 on Unix and refuses to overwrite an existing file. Distribute that credential only to the designated broker via your protected device-management channel. Renew before expiry using a fresh output path and recheck the assignment each time. Stagger renewals across the fleet so enrollment stays within [signing quotas](https://cloud.google.com/kms/quotas). Lifetime defaults to one hour and cannot exceed 24 hours. Disabling KMS signing stops issuance. Previously issued credentials remain subject to verifier revocation and expiry.

## Check a failure

- **HTTP 403** — Check the job's identity, KMS API access and `cloudkms.cryptoKeyVersions.useToSign` permission.
- **Key mismatch** — Check the exact version and independently distributed public pin. Never update trust automatically from the failed response.
- **Integrity failure** — Discard the response. The command checks the [KMS response name, digest acknowledgment and signature checksum](https://cloud.google.com/kms/docs/reference/rest/v1/projects.locations.keyRings.cryptoKeys.cryptoKeyVersions/asymmetricSign), then verifies the DER signature locally.

Run `go test ./pkg/processproof/gcp ./cmd/aiplex-broker-enroll` for local tests using synthetic keys and a mock KMS REST endpoint. These tests require no cloud credentials and do not qualify a deployed IAM policy or HSM.
