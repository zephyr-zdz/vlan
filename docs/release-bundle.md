# Offline release bundle check

Use a trusted source checkout with an independently trusted public key set,
a local Go toolchain and cached dependencies. From its root, point the
command at an isolated, already staged directory. Supply the expected
version independently. This example checks v0.12.0.

```sh
GOPROXY=off GOTOOLCHAIN=local go run ./scripts/verify-bundle v0.12.0 /path/to/bundle
```

Use a stable private directory with trusted parent directories and no
concurrent writers. Avoid parent traversal and symbolic links. The tool
reads files without running or extracting them. It never needs a signing
key. A nonzero exit means stop and investigate. On success it prints
`Verified complete bundle for v0.12.0` for this example. Keep the verified
bytes unchanged and repeat the check if the directory changes.

For a **subset** keep using `go run ./scripts/sign verify DIRECTORY`.
That command checks files present and can succeed with fewer files than
the signed list contains. The full check is optional and does not alter
publishing, installation or updates.

## Expected layout

The current [publisher](../scripts/publish.sh) produces 16 nonempty
regular files, with no extra entries in the directory.

- `SHA256SUMS` and `SHA256SUMS.sig`
- `install.sh`, `install.ps1`, `LICENSES.txt` and `vlan-app-darwin.tar.gz`
- `vlan-OS-ARCH` for darwin, linux and windows on amd64 and arm64
- `vlan-ui-OS-ARCH` for darwin and windows on amd64 and arm64

Windows programs have the additional `.exe` suffix. The verifier uses
the same embedded trust set and signature check as the updater. Each
metadata file is limited to 64 KiB. The signed list must contain exactly
one lowercase SHA-256 digest per payload with the standard text or binary
marker and exact filename. Hashes cover the bytes of all 14 payloads.

The ten programs must report the expected Go module, command, GOOS,
GOARCH, exact vMAJOR.MINOR.PATCH and one shared clean Git revision.
Each must also embed a nonzero RFC 3339 Git commit time (`vcs.time`).
The verifier compares the instant across all CLI and UI programs on both
architectures, so equivalent time zone offsets are accepted.

The app check looks for a nonempty VLAN executable and an XML Info.plist
with the expected bundle identifier, executable name and short version
without the v. It accepts a single gzip stream with less than 512 MiB
of tar data, up to 10,000 regular files and directories under VLAN.app,
printable ASCII paths up to 1,024 bytes and 32 separators, and a plist
up to 1 MiB. Links, traversal and conflicting paths fail. Check layout
changes against the publisher and desktop configuration before use.

## Trust limits

The current signed list binds names and digests. It has no explicit
size, release version, source commit or freshness field. Resizing a file
changes its digest. Version and platform checks inspect embedded metadata
after hashing. They cannot prove that a revision matches a tag, detect
a replay of the same version, or independently date the installers or
licenses. This check does not validate machine instructions, universal
binary slices, Apple code signatures or notarization. Fixtures are
synthetic. Validate compatibility with a separately authorized staged
build before relying on this check for a release.

This leaves the first-install work in issue #9 open. A verifier obtained
from the same mutable location as a download cannot establish initial
trust. A follow-up should specify a signed, versioned inventory with
release identity, platform, size and digest, and use an independently
trusted verifier before either installer runs downloaded code.
