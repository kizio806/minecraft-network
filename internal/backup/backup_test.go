package backup_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/kizio806/minecraft-network/internal/backup"
)

func TestZipSlipRejection(t *testing.T) {
	temp := t.TempDir()
	archivePath := filepath.Join(temp, "slip.tar.gz")

	f, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	h := &tar.Header{
		Name: "../evil.txt",
		Mode: 0600,
		Size: 4,
	}
	if err := tw.WriteHeader(h); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("evil")); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()

	destDir := filepath.Join(temp, "dest")
	_ = os.MkdirAll(destDir, 0700)

	err = backup.ExtractBackupArchive(archivePath, destDir)
	if err == nil || !strings.Contains(err.Error(), "directory traversal") {
		t.Fatalf("expected directory traversal error, got %v", err)
	}
}

func TestCryptoRoundtrip(t *testing.T) {
	temp := t.TempDir()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	idPath := filepath.Join(temp, "id.txt")
	recPath := filepath.Join(temp, "rec.txt")

	if err := os.WriteFile(idPath, []byte(id.String()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recPath, []byte(id.Recipient().String()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	plainPath := filepath.Join(temp, "payload.txt")
	encPath := filepath.Join(temp, "payload.age")
	if err := os.WriteFile(plainPath, []byte("super secret data"), 0600); err != nil {
		t.Fatal(err)
	}

	if err := backup.EncryptBackup(plainPath, encPath, recPath); err != nil {
		t.Fatalf("unexpected encrypt error: %v", err)
	}

	decryptedPath, err := backup.DecryptBackup(encPath, idPath)
	if err != nil {
		t.Fatalf("unexpected decrypt error: %v", err)
	}
	defer os.Remove(decryptedPath)

	content, err := os.ReadFile(decryptedPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "super secret data" {
		t.Fatalf("unexpected content: %s", string(content))
	}
}

func TestDecryptAndExtractBackup_RoundtripAndSecurity(t *testing.T) {
	temp := t.TempDir()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	idPath := filepath.Join(temp, "id.txt")
	recPath := filepath.Join(temp, "rec.txt")
	if err := os.WriteFile(idPath, []byte(id.String()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recPath, []byte(id.Recipient().String()+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Build a valid tar.gz archive in temp
	plainTarGz := filepath.Join(temp, "valid.tar.gz")
	f, err := os.OpenFile(plainTarGz, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	payload := []byte("hello streaming restore")
	if err := tw.WriteHeader(&tar.Header{Name: "configs/test.txt", Mode: 0600, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()

	encPath := filepath.Join(temp, "valid.tar.gz.age")
	if err := backup.EncryptBackup(plainTarGz, encPath, recPath); err != nil {
		t.Fatalf("EncryptBackup failed: %v", err)
	}

	destDir := filepath.Join(temp, "staging")
	if err := os.MkdirAll(destDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := backup.DecryptAndExtractBackup(encPath, idPath, destDir); err != nil {
		t.Fatalf("DecryptAndExtractBackup failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(destDir, "configs", "test.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("expected %q, got %q", payload, got)
	}

	// Verify symlink entries are rejected
	symTarGz := filepath.Join(temp, "sym.tar.gz")
	sf, err := os.OpenFile(symTarGz, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	sgz := gzip.NewWriter(sf)
	stw := tar.NewWriter(sgz)
	if err := stw.WriteHeader(&tar.Header{Name: "configs/evil-link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0777}); err != nil {
		t.Fatal(err)
	}
	_ = stw.Close()
	_ = sgz.Close()
	_ = sf.Close()

	symEnc := filepath.Join(temp, "sym.tar.gz.age")
	if err := backup.EncryptBackup(symTarGz, symEnc, recPath); err != nil {
		t.Fatal(err)
	}
	if err := backup.DecryptAndExtractBackup(symEnc, idPath, destDir); err == nil || !strings.Contains(err.Error(), "links are not permitted") {
		t.Fatalf("expected symlink rejection error, got %v", err)
	}

	// Verify error paths for DecryptAndExtractBackup
	if err := backup.DecryptAndExtractBackup(encPath, filepath.Join(temp, "missing.key"), destDir); err == nil {
		t.Fatal("expected error for missing identity key")
	}
	badKey := filepath.Join(temp, "bad.key")
	_ = os.WriteFile(badKey, []byte("not-an-age-identity"), 0600)
	if err := backup.DecryptAndExtractBackup(encPath, badKey, destDir); err == nil || !strings.Contains(err.Error(), "invalid backup identity") {
		t.Fatalf("expected invalid identity error, got %v", err)
	}
	if err := backup.DecryptAndExtractBackup(filepath.Join(temp, "missing.age"), idPath, destDir); err == nil {
		t.Fatal("expected error for missing archive")
	}
	corruptEnc := filepath.Join(temp, "corrupt.age")
	_ = os.WriteFile(corruptEnc, []byte("not-valid-age-ciphertext"), 0600)
	if err := backup.DecryptAndExtractBackup(corruptEnc, idPath, destDir); err == nil || !strings.Contains(err.Error(), "backup decryption failed") {
		t.Fatalf("expected decryption failure error, got %v", err)
	}
	dirKey := filepath.Join(temp, "dir.key")
	if err := os.MkdirAll(dirKey, 0700); err != nil {
		t.Fatal(err)
	}
	if err := backup.DecryptAndExtractBackup(encPath, dirKey, destDir); err == nil {
		t.Fatal("expected error when identity path is a directory")
	}
}

func TestExtractTarGzStream_Errors(t *testing.T) {
	destDir := t.TempDir()

	t.Run("invalid gzip stream", func(t *testing.T) {
		err := backup.ExtractTarGzStream(strings.NewReader("not-gzip"), destDir)
		if err == nil {
			t.Fatal("expected error for non-gzip stream, got nil")
		}
	})

	t.Run("corrupt tar stream inside valid gzip", func(t *testing.T) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write([]byte("corrupt-tar-header-bytes")); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := backup.ExtractTarGzStream(&buf, destDir); err == nil {
			t.Fatal("expected error for corrupt tar stream, got nil")
		}
	})

	t.Run("hardlink rejected", func(t *testing.T) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{
			Name:     "configs/hardlink",
			Typeflag: tar.TypeLink,
			Linkname: "configs/target",
			Mode:     0600,
		}); err != nil {
			t.Fatal(err)
		}
		_ = tw.Close()
		_ = gz.Close()

		err := backup.ExtractTarGzStream(&buf, destDir)
		if !errors.Is(err, backup.ErrUnsafeArchivePath) {
			t.Fatalf("expected ErrUnsafeArchivePath for hardlink, got %v", err)
		}
	})
}
