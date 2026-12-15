// Command aiplex-broker-enroll issues an administrator-approved device credential.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/gcp"
	"google.golang.org/api/option"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "aiplex-broker-enroll:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, opts ...option.ClientOption) error {
	var issuer gcp.Issuer
	flags := flag.NewFlagSet("aiplex-broker-enroll", flag.ContinueOnError)
	flags.StringVar(&issuer.KeyVersion, "key-version", "", "full Cloud KMS CryptoKeyVersion resource for EC_SIGN_P256_SHA256")
	flags.StringVar(&issuer.KeyID, "kid", "", "issuer key ID pinned by the verifier")
	key := flags.String("issuer-key", "", "file containing the issuer public key (base64 DER SPKI)")
	in := flags.String("enrollment", "", "JSON file with a verified device assignment and public key")
	ttl := flags.Duration("ttl", time.Hour, "enrollment lifetime (maximum 24h)")
	out := flags.String("out", "", "new private output file for the signed enrollment")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *out == "" || *out == "-" || *in == "" || *key == "" || issuer.KeyID == "" || issuer.KeyVersion == "" {
		return errors.New("supply -key-version, -kid, -issuer-key, -enrollment and -out")
	}
	if _, err := os.Lstat(*out); !errors.Is(err, os.ErrNotExist) {
		return errors.New("choose a new -out path in a private directory")
	}
	if *ttl < time.Second || *ttl > processproof.MaxLifetime {
		return errors.New("-ttl must be between 1s and 24h")
	}
	raw, err := readInput(*in)
	if err != nil {
		return fmt.Errorf("read enrollment: %w", err)
	}
	var enrollment processproof.Enrollment
	if err := processproof.DecodeStrict(raw, &enrollment); err != nil {
		return errors.New("invalid enrollment JSON, check field names and duplicates")
	}
	pin, err := readInput(*key)
	if err != nil {
		return fmt.Errorf("read issuer key: %w", err)
	}
	issuer.PublicKey = strings.TrimSpace(string(pin))
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	token, err := issuer.Issue(ctx, enrollment, time.Now(), *ttl, opts...)
	if err != nil {
		return err
	}
	return writeNew(*out, token)
}

func readInput(path string) ([]byte, error) {
	const limit = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(data) > limit {
		return nil, errors.New("input exceeds 64 KiB")
	}
	return data, err
}

// Publish only complete 0600 files. Link fails if another writer won the race.
func writeNew(path, token string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".enrollment-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.WriteString(token)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.New("cannot persist the complete enrollment")
	}
	return os.Link(f.Name(), path)
}
