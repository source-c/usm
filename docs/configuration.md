# Configuration Management

This document describes the versioned configuration management system for USM using [Viracochan](https://github.com/source-c/viracochan).

## Features

- **Versioned Configurations**: Every preference change creates a new immutable version
- **Cryptographic Integrity**: SHA-512 checksums ensure data integrity (SHA-256 for versions written before the switch)
- **Authenticity**: every version is signed with the device's keys and unsigned or foreign-signed versions are rejected
- **Post-Quantum Signatures**: each version carries a secp256k1 Schnorr and an ML-DSA-65 (FIPS 204) signature, and both are required
- **Chain Validation**: Each version links to its predecessor via checksums
- **Journaling**: All changes are recorded in an append-only journal
- **State Reconstruction**: Rebuild state from journal entries
- **Migration Support**: Seamless migration from legacy `usm.json` format

## Library Version

USM uses Viracochan **v0.3.0**, which requires **Go 1.27 or newer** (the library relies on `os.Root` and `crypto/mldsa` from the standard library).

Chains written by earlier library versions remain readable and extendable. This is covered by the fixtures in
`internal/config/testdata/` (written by v0.1.1) and the tests in `internal/config/compatibility_test.go`.

### Behaviour to be aware of

- **Existing chains are never overwritten**: creating a configuration that already exists fails. If the latest version cannot be read
  (for example, it is corrupt), storing a new state returns that error instead of restarting the chain from version 1.
- **History is strict**: `GetHistory` fails when a listed version cannot be loaded, rather than silently leaving it out.
- **Version files are checked against their name**: a file stored as `vN.json` must contain version `N`.
- **Journal entries must agree with their configuration**: chain validation rejects an entry whose version, checksum, previous checksum
  or time differs from the configuration it records.
- **Storage is confined to its directory**: all file access goes through a directory handle (`os.Root`). Symbolic links inside
  `<storage root>/config` that point outside it are refused.
- **Durability depends on the platform**: on Linux and FreeBSD every write is flushed to stable storage (`fsync`) before it is reported
  as done. On other platforms (macOS, Windows, mobile) writes are atomic but not flushed, so the most recent change can be lost if the
  machine itself goes down.
- **The journal is appended in place**: recording a change writes only the new entry instead of rewriting the whole journal. An entry
  left incomplete by a crash is ignored on read and removed before the next append.


## Security Model

All of this is implemented in `internal/config/security.go`.

### Signed, verified chains

Every configuration version is signed when it is written, and every version is checked when it is read. A version that is unsigned,
signed by other keys, or whose content does not match its signatures is rejected with an error. It is never replaced by defaults,
treated as an empty catalogue, or overwritten.

Signing is **hybrid**: each version carries two signatures, a secp256k1 Schnorr signature and an ML-DSA-65 (FIPS 204) signature.
Verification requires **both**. A version carrying only the Schnorr signature, which is what someone able to break elliptic-curve
keys with a quantum computer could forge, is rejected.

New versions are checksummed with SHA-512. Versions written earlier keep their SHA-256 checksum and stay valid; the chain links
across the switch.

### Device signing keys

There is no separate key file. Both signing keys are derived from the device identity in `<storage root>/peer.key`, the same
Ed25519 key that identifies the device to its sync peers. Derivation uses HKDF-SHA512 over the key's 32-byte seed, with a distinct
label for the Schnorr key and for the ML-DSA seed, so the three keys are independent of each other.

Deriving from the seed keeps the signatures post-quantum. The peer ID visible on the network is the Ed25519 public key; a quantum
computer could recover the signing scalar from it, but not the seed that scalar was hashed from, so the derived ML-DSA key stays
out of reach.

`peer.key` is created on first use if it does not exist. It is written atomically with owner-only permissions (`0600`), flushed to
disk before anything is signed, and has its permissions tightened on load if they were widened. A key file that exists but cannot
be read or decoded is an error and is never replaced.

The keys are per device: chains are local, and sync exchanges catalogue contents, not chain files.

### Adopting chains written before signing

Chains created by earlier USM versions are unsigned. They are signed **once**: every chain is validated first (checksums and
links), then every stored version and journal entry receives both signatures. Completion is recorded in the marker file
`<storage root>/config.adopted`. If the process is interrupted before the marker is written, adoption is repeated on the next
start and skips versions that are already signed.

Once the marker exists, an unsigned or foreign-signed version is never signed again. This is deliberate: otherwise stripping the
signatures from a tampered chain would be enough to have it trusted on the next start.

A chain left broken by an earlier version (a missing version file, a chain that was restarted, a journal that ends before the
stored versions do) cannot be adopted. Because such a chain was never authenticated, it carries no trust to lose: the whole chain
directory is moved aside to `<storage root>/config.unverified-<timestamp>` and a fresh signed chain is built from the vault
catalogue in `usm.json`. Nothing is deleted. This happens only during first adoption and never for a chain that carries
signatures from other keys.

### Rehearsing an upgrade

`internal/upgrade` holds a test that runs this version over a **copy** of an existing data directory and checks that nothing is
lost. The source directory is only read, and the test fails if it changed.

```bash
# application state, trusted peers, device identity and catalogue chain
USM_UPGRADE_DATA="$HOME/.usm" go test ./internal/upgrade/ -run TestUpgradeRehearsal -v

# additionally unlock each vault, read every item, upgrade the key and read every item again
USM_UPGRADE_DATA="$HOME/.usm" USM_UPGRADE_PASSWORDS='personal=...,work=...' go test ./internal/upgrade/ -run TestUpgradeRehearsal -v
```

### Failing closed

- The whole catalogue chain is verified when it is opened, at launch and when sync is enabled from the preferences.
- If the keys cannot be prepared or the chain does not verify, **sync stays off**. There is no fallback to the unauthenticated
  catalogue in `usm.json`.
- Only a chain that does not exist yet is treated as empty. Any other read error is reported to the caller.

### Limits

- The identity key is stored on the same device as the data. Signatures protect against tampering by anyone who can modify the
  chain directory but cannot read `peer.key`; an attacker who can read it can sign their own versions, and one who can also delete
  `config.adopted` can have an unsigned chain adopted. This matches the threat model in the README (no attackers on the local
  machine).
- Chain trust is tied to the device identity. Replacing `peer.key` (there is no identity rotation today) invalidates the chains
  signed with the keys derived from it.
- A signature does not cover the ID a version is stored under, and deleting the newest versions of a chain is not detected.
- If `peer.key` is lost while a signed chain exists, the chain is rejected and sync stays off. To recover, remove
  `<storage root>/config`; the catalogue chain is then rebuilt from the vault catalogue and signed with the new identity. The chain
  history is lost and peers have to be paired again; the vaults are not affected.
- After this change, older USM builds cannot validate versions written with SHA-512 checksums, so downgrading is not supported.
- Each version is about 9 KB larger (two signatures, stored in the version file and in the journal).

## Architecture

The integration follows a simple adapter pattern:

```
USM Application
      ↓
CatalogueManager / StorageAdapter
      ↓
PrepareSigner (keys derived from peer.key) → signed, verifying Viracochan manager
      ↓
Viracochan Library
      ↓
File Storage
```

## Key Components

The configuration system is implemented in `internal/config/` with the following components:

### Security (`internal/config/security.go`)
- Derives the device signing keys from the peer identity (`PrepareSigner`)
- Signs chains written before signing was introduced, once
- Builds the signing, verifying Viracochan manager used by every other component

### Identity (`internal/identity/identity.go`)
- Loads or creates the device identity key (`peer.key`) used by sync and by the chain signer
- Never replaces a key file that exists but cannot be read

### CatalogueManager (`internal/config/catalogue.go`)
- Stores the vault catalogue used by sync negotiation as a signed chain
- `OpenCatalogueManager` prepares the keys, verifies the whole chain and wires the manager into the storage
- `VerifyIntegrity` validates checksums, links, journal consistency and signatures of the full history

### Manager (`internal/config/manager.go`)
- Wraps Viracochan for USM-specific operations
- Handles conversion between USM's AppState and Viracochan's content format
- Provides versioning, history, and rollback capabilities

### StorageAdapter (`internal/config/storage_adapter.go`)
- Implements the existing `AppStateStorage` interface
- Drop-in replacement for existing storage implementations
- Adds versioning capabilities transparently

### Migration (`internal/config/migration.go`)
- Migrates existing `usm.json` files to versioned format
- Creates backups of legacy configuration
- Supports export back to legacy format for compatibility

### Watch (`internal/config/watch.go`)
- Real-time configuration change monitoring
- Disaster recovery through state reconstruction
- Import/export for backup and restore

### Preferences (`internal/config/preferences.go`)
- Handles conversion between USM preferences and Viracochan content
- Maintains all existing preference structures
- Ensures backward compatibility

## Usage

### Basic Integration

```go
// Create versioned storage
storage, err := config.CreateVersionedStorage("/path/to/storage")
if err != nil {
    log.Fatal(err)
}

// Use as normal AppStateStorage
appState, err := storage.LoadAppState()
err = storage.StoreAppState(appState)
```

### Advanced Features

```go
// Get configuration history
history, err := storage.GetHistory()

// Rollback to specific version
state, err := storage.Rollback(3)

// Validate chain integrity
err = storage.ValidateChain()

// Watch for changes
ctx := context.Background()
changes, err := storage.(*StorageAdapter).manager.WatchAppState(ctx, 1*time.Second)
for state := range changes {
    log.Printf("Config updated: %+v", state)
}
```

## Migration

The system automatically migrates existing `usm.json` files:

1. On first run, detects existing `usm.json`
2. Imports configuration as version 1
3. Creates `usm.json.backup` for safety
4. All future changes create new versions

## Testing

Run the comprehensive test suite:

```bash
go test ./internal/config/...
```
