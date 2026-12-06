# `skill-bundle-digest/v1` contract

Shared canonical test vectors for AIPlex's v1 skill-bundle content digest
(`pkg/skillsplex/bundle.go`, `CanonicalDigest` and `hashSortedFiles`).

## Algorithm

Given a non-empty list of `(path, content)` UTF-8 files:

1. Enforce bounds:
   - `1 <= len(files) <= 200` (`MaxFilesPerBundle`)
   - `1 <= len(path) <= 256` bytes (`MaxPathLength`)
   - `sum(len(content)) <= 1048576` bytes (`MaxBundleBytes`, 1 MiB)
2. Validate every `path`:
   - Valid UTF-8
   - Relative POSIX path: no leading `/`, no trailing `/`, no `\`, no ASCII
     control characters (`< 0x20` or `0x7f`), no empty, `.`, or `..` segments,
     and canonical under `path.Clean`
   - No duplicate paths within the bundle
3. Validate every `content` is valid UTF-8. If `path == "SKILL.md"`, its
   markdown body (or frontmatter + body) must be non-empty and any leading YAML
   frontmatter must be properly closed and valid.
4. Sort files lexicographically by UTF-8 byte order of `path`.
5. Compute SHA-256 over:

   ```text
   "aiplex-skill-bundle-v1\x00"
   || concat_i( u64_be(len(path_utf8)) || path_utf8 || u64_be(len(content_utf8)) || content_utf8 )
   ```

   and format the result as `"sha256:" + lowercase_hex(digest)`.

## Vector format

`vectors.json` holds an ordered array of test cases. Each entry specifies:

- `id`: unique snake_case identifier
- `category`: group (`basic`, `path_ordering`, `unicode`, `empty_content`,
  `duplicate_path`, `size_limits`, `invalid_path`)
- `description`: human-readable rationale
- `files`: explicit list of `{"path": string, "content": string}` entries,
  where an entry may alternatively specify
  `"content_repeat": {"unit": string, "count": integer}` to expand `content`
  to `repeat(unit, count)` without bloating the JSON file
- `files_generate` (optional): `{"prefix": string, "suffix": string, "count": integer, "content": string}`
  expanding to `count` files named `fmt("%s%03d%s", prefix, i, suffix)` for
  `0 <= i < count`
- `expect_digest`: expected `"sha256:..."` string when `expect_error` is `false`
- `expect_error`: boolean indicating whether `CanonicalDigest` must reject the input
- `error_kind` (when `expect_error` is `true`): stable classification of the
  rejection reason

`known-deviations.json` lists any vector IDs where a specific consumer
intentionally diverges from the contract. It starts empty (`[]`) in the
canonical contract and MUST be asserted bidirectionally: an unlisted mismatch
fails, and a listed deviation that starts matching also fails.

## Cross-repo consumption convention

This directory is the pilot for cross-repo contract distribution:

1. **Vendor offline.** Consuming repositories (such as `branchyard`) copy
   `contracts/skill-bundle-digest/v1/` into their own repository along with a
   pin file recording:
   - the upstream `aiplex` git commit SHA;
   - the SHA-256 hash of `MANIFEST.sha256` itself.
2. **Verify integrity before replay.** Consumer CI verifies that every file
   listed in `MANIFEST.sha256` matches its recorded SHA-256 digest and that the
   SHA-256 of `MANIFEST.sha256` matches the consumer's pin.
3. **Replay offline in CI.** Consumer CI replays every vector in `vectors.json`
   against its own implementation without network access, asserting both
   expected digests/errors and bidirectional `known-deviations.json` compliance.
4. **Update deliberately.** Contract changes in `aiplex` bump the vectors and
   `MANIFEST.sha256` together (or introduce `v2/` for breaking changes);
   consumers update their vendored copy and pin in an explicit PR.
