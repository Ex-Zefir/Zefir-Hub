package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Only public data may appear in this file. encoding/json serializes the
// Ed25519 public key and signatures as standard padded base64.
type releaseProof struct {
	Version         string                 `json:"version"`
	Repo            string                 `json:"repo"`
	PublicKey       ed25519.PublicKey      `json:"publicKey"`
	Binaries        map[string]binaryProof `json:"binaries"`
	InstallerSHA256 string                 `json:"installerSHA256"`
	Signature       []byte                 `json:"signature,omitempty"`
}

type binaryProof struct {
	SHA256    string `json:"sha256"`
	Signature []byte `json:"signature"`
}

// The executable updater protocol is shared with the hub and agent.
func (p releaseProof) binary(name, digest string, key ed25519.PrivateKey) ([]byte, error) {
	message := []byte(name + "\n" + p.Version + "\n" + digest)
	if key != nil {
		p.Binaries[name] = binaryProof{SHA256: digest, Signature: ed25519.Sign(key, message)}
	}
	b, ok := p.Binaries[name]
	if !ok || b.SHA256 != digest {
		return nil, fmt.Errorf("SHA-256 файла %s отличается от подписанной сборки", name)
	}
	if !ed25519.Verify(p.PublicKey, message, b.Signature) {
		return nil, fmt.Errorf("неверная подпись файла %s", name)
	}
	return b.Signature, nil
}

// Sign the full manifest separately to bind the installer and repository.
// json.Marshal sorts map keys, so indentation and line endings are irrelevant.
func (p releaseProof) message() ([]byte, error) {
	p.Signature = nil
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	return append([]byte("zefir-release-v1\n"), data...), nil
}

func loadProof(path, version, repo string) (releaseProof, error) {
	var p releaseProof
	f, err := os.Open(path)
	if err != nil {
		return p, err
	}
	defer f.Close()
	const maxSize = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return p, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > maxSize || dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
		return p, errors.New("неверный формат JSON с подписями релиза")
	}
	if p.Version != version || p.Repo != repo {
		return p, errors.New("репозиторий или версия не совпадает с подписанной сборкой")
	}
	if len(p.PublicKey) != ed25519.PublicKeySize || len(p.Binaries) != 4 || len(p.InstallerSHA256) != 64 {
		return p, errors.New("неполный набор данных подписанной сборки")
	}
	message, err := p.message()
	if err != nil || !ed25519.Verify(p.PublicKey, message, p.Signature) {
		return p, errors.New("подпись описания релиза недействительна")
	}
	return p, nil
}

func (p releaseProof) save(path, keyPath string, key ed25519.PrivateKey) error {
	if dst, err := os.Stat(path); err == nil {
		src, err := os.Stat(keyPath)
		if err != nil {
			return err
		}
		if os.SameFile(src, dst) {
			return errors.New("для JSON и закрытого ключа нужны разные пути")
		}
	}
	message, err := p.message()
	if err != nil {
		return err
	}
	p.Signature = ed25519.Sign(key, message)
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".proof-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
