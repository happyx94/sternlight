package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// outFlags registers -o and --force for commands that save a file.
type outFlags struct {
	path  string
	force bool
}

func (o *outFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&o.path, "o", "", "write to this file, or - for stdout (default: a name from the ID)")
	fs.BoolVar(&o.force, "force", false, "overwrite an existing file")
}

// safeName turns an ID into a file name without path separators.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			return r
		}
		return '_'
	}, s)
	s = strings.TrimLeft(s, ".")
	if s == "" {
		s = "out"
	}
	return s
}

// save writes what open returns to the -o target. The file only appears
// under its final name once the copy is complete, so a failed download
// leaves no partial file behind.
func (a *app) save(ctx context.Context, o *outFlags, defName string, open func(context.Context) (io.ReadCloser, error)) error {
	target := o.path
	if target == "" {
		target = safeName(defName)
	}
	if target == "-" {
		if f, ok := a.env.Stdout.(*os.File); ok {
			if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
				return errors.New("refusing to write binary data to a terminal; redirect stdout or use -o FILE")
			}
		}
		rc, err := open(ctx)
		if err != nil {
			return err
		}
		defer rc.Close()
		_, err = io.Copy(a.env.Stdout, rc)
		return err
	}
	if err := o.check(target); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".part-*")
	if err != nil {
		return err
	}
	rc, err := open(ctx)
	if err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	defer rc.Close()
	n, err := io.Copy(tmp, rc)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n == 0 {
		err = errors.New("server sent an empty file")
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), fileMode()); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := place(tmp.Name(), target, o.force); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if a.json {
		return printJSON(a.env.Stdout, map[string]any{"file": target, "bytes": n})
	}
	fmt.Fprintf(a.env.Stdout, "%s (%s)\n", target, humanBytes(n))
	return nil
}

// bytesReader adapts a []byte result to save.
func bytesReader(b []byte, err error) (io.ReadCloser, error) {
	if err != nil {
		return nil, err
	}
	return io.NopCloser(strings.NewReader(string(b))), nil
}

// check fails early, before anything is fetched or started, when target
// can't be written: it exists without --force, or its directory is missing.
func (o *outFlags) check(target string) error {
	if target == "" || target == "-" {
		return nil
	}
	if !o.force {
		if _, err := os.Lstat(target); err == nil {
			return fmt.Errorf("%s exists; pass --force to overwrite", target)
		}
	}
	if st, err := os.Stat(filepath.Dir(target)); err != nil {
		return err
	} else if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", filepath.Dir(target))
	}
	return nil
}

// place moves the finished temp file to target. Without force it links
// first, which fails if target appeared in the meantime.
func place(tmp, target string, force bool) error {
	if force {
		return os.Rename(tmp, target)
	}
	err := os.Link(tmp, target)
	if err == nil {
		return os.Remove(tmp)
	}
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s exists; pass --force to overwrite", target)
	}
	// Some file systems have no hard links.
	if _, serr := os.Lstat(target); serr == nil {
		return fmt.Errorf("%s exists; pass --force to overwrite", target)
	}
	return os.Rename(tmp, target)
}
