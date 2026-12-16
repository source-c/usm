package config

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"apps.z7.ai/usm/internal/identity"
	"apps.z7.ai/usm/internal/usm"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/source-c/viracochan"
)

const (
	// adoptionMarkerFileName is the file, kept next to the peer key, recording that the chains
	// written before signing was introduced have been signed
	adoptionMarkerFileName = "config.adopted"
	// adoptionMarkerFileMode restricts the marker file to its owner
	adoptionMarkerFileMode = 0o600
	// unverifiedSuffix is appended, with a timestamp, to a chain directory that was set aside
	unverifiedSuffix = ".unverified-"
	// derivedKeySize is the size in bytes of both the Schnorr private key and the ML-DSA seed
	derivedKeySize = 32
	// schnorrKeyInfo and mldsaSeedInfo are the HKDF labels separating the derived signing keys from
	// each other and from any other use of the peer key.
	// ATTN: changing a label changes the derived key and invalidates every chain signed with it.
	schnorrKeyInfo = "usm/config-chain/schnorr-secp256k1/v1"
	mldsaSeedInfo  = "usm/config-chain/mldsa65/v1"
)

// ErrSignerRequired is returned when a configuration manager is created without a post-quantum signer.
var ErrSignerRequired = errors.New("a post-quantum signer is required")

// PrepareSigner returns the hybrid signer of this device, which writes a secp256k1 Schnorr and an
// ML-DSA-65 (post-quantum) signature on every configuration version. Its keys are derived from the
// device identity in peerKeyPath, which is created if it does not exist yet.
//
// On first use every chain already stored under storagePath is signed, so that chains written
// before signing was introduced stay readable. This is recorded in a marker file next to the peer key.
//
// ATTN: unsigned chains are adopted only while the marker does not exist. Afterwards an unsigned or
// foreign-signed version is never signed here; it is rejected on read instead. Otherwise stripping
// the signatures from a tampered chain would be enough to get it trusted again.
func PrepareSigner(ctx context.Context, peerKeyPath, storagePath string) (*viracochan.Signer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	peerKey, err := identity.LoadOrCreate(peerKeyPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load the device identity: %w", err)
	}

	signer, err := deriveSigner(peerKey)
	if err != nil {
		return nil, err
	}

	markerPath := filepath.Join(filepath.Dir(peerKeyPath), adoptionMarkerFileName)
	adopted, err := fileExists(markerPath)
	if err != nil {
		return nil, fmt.Errorf("failed to check the chain adoption marker: %w", err)
	}
	if adopted {
		return signer, nil
	}

	if err := adoptAndVerifyChains(ctx, storagePath, signer); err != nil {
		// ATTN: chains written before signing was introduced were never authenticated, so one that is
		// broken carries no trust to lose. It is set aside and rebuilt from the application state
		// rather than leaving sync switched off. This never applies to a chain signed by other keys.
		recovered, recoverErr := setAsideUnsignedChains(storagePath, signer, err)
		if recoverErr != nil {
			return nil, recoverErr
		}
		if !recovered {
			return nil, fmt.Errorf("failed to sign existing configuration chains: %w", err)
		}
	}

	// ATTN: the marker is written only after every version is signed, so an interrupted adoption is
	// repeated on the next start. Adoption skips versions that already carry this signer's signatures.
	if err := os.WriteFile(markerPath, []byte(signer.PublicKey()+"\n"), adoptionMarkerFileMode); err != nil {
		return nil, fmt.Errorf("failed to record the chain adoption: %w", err)
	}

	return signer, nil
}

// deriveSigner derives the chain signing keys from the device identity key.
//
// ATTN: the keys are derived from the 32-byte Ed25519 seed, not from the signing scalar or the public
// key. A quantum computer can recover the scalar from the public key (the peer ID, which is visible
// on the network), but not the seed the scalar was hashed from, so the derived ML-DSA key stays
// out of reach and the signatures remain post-quantum.
func deriveSigner(peerKey crypto.PrivKey) (*viracochan.Signer, error) {
	seed, err := ed25519Seed(peerKey)
	if err != nil {
		return nil, err
	}

	schnorrKey, err := hkdf.Key(sha512.New, seed, nil, schnorrKeyInfo, derivedKeySize)
	if err != nil {
		return nil, fmt.Errorf("failed to derive the signing key: %w", err)
	}
	mldsaSeed, err := hkdf.Key(sha512.New, seed, nil, mldsaSeedInfo, derivedKeySize)
	if err != nil {
		return nil, fmt.Errorf("failed to derive the signing key: %w", err)
	}

	signer, err := viracochan.NewHybridSignerFromKeys(hex.EncodeToString(schnorrKey), hex.EncodeToString(mldsaSeed))
	if err != nil {
		return nil, fmt.Errorf("failed to create the config signer: %w", err)
	}

	return signer, nil
}

// ed25519Seed extracts the 32-byte seed of an Ed25519 identity key.
func ed25519Seed(peerKey crypto.PrivKey) ([]byte, error) {
	if peerKey == nil {
		return nil, errors.New("device identity key is required")
	}

	std, err := crypto.PrivKeyToStdKey(peerKey)
	if err != nil {
		return nil, fmt.Errorf("unsupported device identity key: %w", err)
	}

	switch key := std.(type) {
	case *ed25519.PrivateKey:
		return key.Seed(), nil
	case ed25519.PrivateKey:
		return key.Seed(), nil
	default:
		return nil, fmt.Errorf("unsupported device identity key type %T: Ed25519 is required", std)
	}
}

// fileExists reports whether a file exists, returning any error other than "not found".
func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// adoptAndVerifyChains signs the chains stored under storagePath and then checks that every one of
// them validates under the signing, verifying manager the application will use.
func adoptAndVerifyChains(ctx context.Context, storagePath string, signer *viracochan.Signer) error {
	if err := adoptExistingChains(ctx, storagePath, signer); err != nil {
		return err
	}

	vcManager, err := newSecuredVCManager(storagePath, signer)
	if err != nil {
		return err
	}

	ids, err := vcManager.List(ctx)
	if err != nil {
		return fmt.Errorf("failed to list configuration chains: %w", err)
	}
	for _, id := range ids {
		if err := vcManager.ValidateChain(ctx, id); err != nil {
			return fmt.Errorf("configuration chain %q failed verification: %w", id, err)
		}

		// ATTN: the latest state is rebuilt from the journal. If stored versions exist beyond what the
		// journal records, that state is stale, which for the vault catalogue would make sync
		// negotiation work from outdated vault versions.
		latest, err := vcManager.GetLatest(ctx, id)
		if err != nil {
			return fmt.Errorf("configuration chain %q could not be loaded: %w", id, err)
		}
		history, err := vcManager.GetHistory(ctx, id)
		if err != nil {
			return fmt.Errorf("configuration chain %q has unreadable versions: %w", id, err)
		}
		if len(history) > 0 && history[len(history)-1].Meta.Version != latest.Meta.Version {
			return fmt.Errorf("configuration chain %q: journal ends at version %d but version %d is stored",
				id, latest.Meta.Version, history[len(history)-1].Meta.Version)
		}
	}

	return nil
}

// setAsideUnsignedChains moves a storage directory whose chains could not be adopted out of the way,
// so that fresh chains are created in its place. It reports false, and moves nothing, when the
// directory holds anything signed by keys other than the signer's: such data is never discarded.
func setAsideUnsignedChains(storagePath string, signer *viracochan.Signer, cause error) (bool, error) {
	foreign, err := holdsForeignSignatures(storagePath, signer)
	if err != nil {
		return false, fmt.Errorf("failed to inspect configuration chains: %w", err)
	}
	if foreign {
		return false, nil
	}

	asidePath := fmt.Sprintf("%s%s%d", storagePath, unverifiedSuffix, time.Now().UTC().UnixNano())
	if err := os.Rename(storagePath, asidePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("failed to set aside configuration chains: %w", err)
	}

	log.Printf("config: chains written by an earlier version could not be verified (%v); moved to %s and starting fresh", cause, asidePath)
	return true, nil
}

// holdsForeignSignatures reports whether anything stored under storagePath, version files or journal
// entries, carries a signature that is not the signer's. Unsigned and unreadable content does not count.
func holdsForeignSignatures(storagePath string, signer *viracochan.Signer) (bool, error) {
	foreign := false
	isForeign := func(cfg *viracochan.Config) bool {
		return cfg != nil && cfg.Meta.Signed() && viracochan.VerifyConfigSignature(cfg, signer.PublicKey()) != nil
	}

	err := filepath.WalkDir(storagePath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if foreign || !d.Type().IsRegular() {
			return nil
		}

		data, err := os.ReadFile(path) //nolint:gosec // path is inside the application-controlled storage
		if err != nil {
			return err
		}

		for line := range bytes.Lines(data) {
			// A version file is one config; a journal line is an entry that embeds one
			cfg := &viracochan.Config{}
			entry := &viracochan.JournalEntry{}
			if json.Unmarshal(line, cfg) == nil && isForeign(cfg) {
				foreign = true
			}
			if json.Unmarshal(line, entry) == nil && isForeign(entry.Config) {
				foreign = true
			}
		}
		return nil
	})

	return foreign, err
}

// adoptExistingChains signs every stored version of every chain under storagePath, and the journal,
// with the given signer. Chains are validated first and nothing is written if any of them is broken.
func adoptExistingChains(ctx context.Context, storagePath string, signer *viracochan.Signer) error {
	storage, err := viracochan.NewFileStorage(storagePath)
	if err != nil {
		return fmt.Errorf("failed to create viracochan storage: %w", err)
	}

	vcManager, err := viracochan.NewManager(storage, viracochan.WithSigner(signer))
	if err != nil {
		return fmt.Errorf("failed to create viracochan manager: %w", err)
	}

	_, err = vcManager.CounterSign(ctx, viracochan.CounterSignOptions{AllowUnsigned: true})
	return err
}

// newSecuredVCManager creates a Viracochan manager that signs every version it writes with the given
// hybrid signer, rejects on read anything not signed by it, and checksums new versions with SHA-512.
func newSecuredVCManager(storagePath string, signer *viracochan.Signer) (*viracochan.Manager, error) {
	if signer == nil || !signer.PostQuantum() {
		return nil, ErrSignerRequired
	}

	storage, err := viracochan.NewFileStorage(storagePath)
	if err != nil {
		return nil, fmt.Errorf("failed to create viracochan storage: %w", err)
	}

	// ATTN: with no keys given, verification trusts the signer's own public key. For a hybrid signer
	// that key requires both signatures, so a version carrying only a (forgeable by a quantum
	// computer) Schnorr signature is rejected.
	vcManager, err := viracochan.NewManager(
		storage,
		viracochan.WithSigner(signer),
		viracochan.WithSignatureVerification(),
		viracochan.WithChecksumAlgorithm(viracochan.ChecksumSHA512),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create viracochan manager: %w", err)
	}

	return vcManager, nil
}

// PeerKeyPath returns the path of the device identity key for the given storage root.
func PeerKeyPath(storageRoot string) string {
	return filepath.Join(storageRoot, usm.PeerKeyFileName)
}
