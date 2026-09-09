// Package image ingests an OCI tarball into the local registry.
//
// This is an explicit verb rather than an image source resolved at deploy time,
// which keeps a single deploy path — every service references a registry ref —
// and matches how it is actually used: in development you build locally, and
// tarballs exist to carry an image to the Pi without depending on good network.
//
// Format must be oci-archive, never docker-archive: the docker-archive
// transport recompresses and changes digests, which in testing left two copies
// of the base layer, wasting roughly 32MB of card.
package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const (
	KindHTTPS = "https"
	KindFile  = "file"
)

type Source struct {
	Kind string
	Path string
}

func ParseSource(s string) (Source, error) {
	switch {
	case strings.HasPrefix(s, "https://"):
		return Source{Kind: KindHTTPS, Path: s}, nil
	case strings.HasPrefix(s, "file://"):
		return Source{Kind: KindFile, Path: strings.TrimPrefix(s, "file://")}, nil
	default:
		return Source{}, fmt.Errorf("fonte %q nao reconhecida: use https:// ou file://", s)
	}
}

func verifySHA256(path, want string) error {
	if want == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("sha256 divergente: esperava %s, obteve %s", want, got)
	}
	return nil
}

func Import(ctx context.Context, src Source, ref, wantSHA256 string) error {
	if ref == "" {
		return fmt.Errorf("informe a ref de destino com --as, por exemplo --as registry.denanis.lan/app:1.0.0")
	}

	local := src.Path
	if src.Kind == KindHTTPS {
		tmp, err := os.CreateTemp("", "homelab-*.oci.tar")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		tmp.Close()
		if err := run(ctx, "curl", "-fsSL", "-o", tmp.Name(), src.Path); err != nil {
			return fmt.Errorf("baixando %s: %w", src.Path, err)
		}
		local = tmp.Name()
	}

	if err := verifySHA256(local, wantSHA256); err != nil {
		return err
	}

	// regctl is the only tool that imports a tarball straight into a registry
	// ref preserving the digest byte for byte.
	if err := run(ctx, "regctl", "image", "import", ref, local); err != nil {
		return fmt.Errorf("importando %s para %s: %w", src.Path, ref, err)
	}
	return nil
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, stderr.String())
	}
	return nil
}
