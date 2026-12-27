package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const SetupTokenFilename = "setup-token"

const setupTokenLength = 64 // 32 random bytes encoded as hex

type setupProof struct {
	path   string
	digest [sha256.Size]byte
}

// PrepareSetupProof runs after migration and before accepting requests.
func (s *Service) PrepareSetupProof(configDir string) error {
	s.setupProof = nil
	path := filepath.Join(configDir, SetupTokenFilename)
	complete, err := s.setupComplete()
	if err != nil {
		return err
	}
	if complete {
		// A crash after commit may have left the file behind. The database
		// still prevents its use even if the file cannot be removed.
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0600 {
			_ = os.Remove(path)
		}
		return nil
	}

	proof, err := readSetupProof(path)
	if errors.Is(err, os.ErrNotExist) {
		if err = createSetupProof(path); err != nil {
			return err
		}
		proof, err = readSetupProof(path)
	}
	if err != nil {
		return err
	}
	s.setupProof = &setupProof{path: path, digest: sha256.Sum256(proof)}
	return nil
}

func createSetupProof(path string) error {
	// Publish only a complete file. Link does not replace a proof published
	// by another startup using the same config directory.
	file, err := os.CreateTemp(filepath.Dir(path), ".setup-token-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())

	var random [setupTokenLength / 2]byte
	rand.Read(random[:])
	_, err = file.WriteString(hex.EncodeToString(random[:]) + "\n")
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err := errors.Join(err, closeErr); err != nil {
		return err
	}
	err = os.Link(file.Name(), path)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

func readSetupProof(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("setup-token must be a regular owner-only (0600) file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) || opened.Mode().Perm() != 0600 {
		return nil, errors.New("setup-token changed while opening")
	}
	proof, err := io.ReadAll(io.LimitReader(file, setupTokenLength+2))
	if err != nil {
		return nil, err
	}
	if len(proof) != setupTokenLength+1 || proof[setupTokenLength] != '\n' {
		return nil, errors.New("setup-token is malformed")
	}
	proof = proof[:setupTokenLength]
	if _, err := hex.DecodeString(string(proof)); err != nil {
		return nil, errors.New("setup-token is malformed")
	}
	return proof, nil
}

func (p *setupProof) matches(proof string) bool {
	if p == nil || len(proof) != setupTokenLength {
		return false
	}
	digest := sha256.Sum256([]byte(proof))
	return subtle.ConstantTimeCompare(p.digest[:], digest[:]) == 1
}
