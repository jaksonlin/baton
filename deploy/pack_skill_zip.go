//go:build ignore

package main

import (
	"archive/zip"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	srcDir := flag.String("src", "", "Source directory to archive")
	outZip := flag.String("out", "", "Output .zip file path")
	flag.Parse()

	if strings.TrimSpace(*srcDir) == "" || strings.TrimSpace(*outZip) == "" {
		fmt.Fprintln(os.Stderr, "usage: pack_skill_zip -src <dir> -out <file.zip>")
		os.Exit(2)
	}
	absSrc, err := filepath.Abs(*srcDir)
	if err != nil {
		fatalf("resolve src: %v", err)
	}
	parent := filepath.Dir(absSrc)

	if err := os.MkdirAll(filepath.Dir(*outZip), 0o755); err != nil {
		fatalf("mkdir out dir: %v", err)
	}
	tmpOut := *outZip + ".tmp"
	zf, err := os.Create(tmpOut)
	if err != nil {
		fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(zf)

	err = filepath.WalkDir(absSrc, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(parent, p)
		if err != nil {
			return err
		}
		slash := filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}

		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = slash
		hdr.Method = zip.Deflate
		hdr.SetMode(unixModeForEntry(slash))

		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, cpErr := io.Copy(w, f)
		_ = f.Close()
		return cpErr
	})
	if err != nil {
		_ = zw.Close()
		_ = zf.Close()
		_ = os.Remove(tmpOut)
		fatalf("pack %q: %v", absSrc, err)
	}
	if err := zw.Close(); err != nil {
		_ = zf.Close()
		_ = os.Remove(tmpOut)
		fatalf("close zip writer: %v", err)
	}
	if err := zf.Close(); err != nil {
		_ = os.Remove(tmpOut)
		fatalf("close zip file: %v", err)
	}
	if err := os.Rename(tmpOut, *outZip); err != nil {
		_ = os.Remove(tmpOut)
		fatalf("rename zip: %v", err)
	}
}

func unixModeForEntry(slashPath string) fs.FileMode {
	base := filepath.Base(slashPath)
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".exe") || strings.HasPrefix(lower, "baton-note-darwin-") {
		return 0o755
	}
	return 0o644
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
