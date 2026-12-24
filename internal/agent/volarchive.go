package agent

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Volume backups (ADR 0035): the archiver and extractor run as `servera-agent volume-archive` and
// `volume-extract` in a helper container that mounts the volume, and stream a gzip'd tar through
// stdout and stdin to the agent.

// ArchiveSummary is what the archiver reports on stderr, on its last line, after the archive.
type ArchiveSummary struct {
	Files   int      `json:"files"`
	Bytes   int64    `json:"bytes"` // of file contents, before compression
	Skipped int      `json:"skipped"`
	Changed []string `json:"changed"` // files whose size or time changed while they were read
}

// summaryPrefix marks the summary line among anything else on stderr.
const summaryPrefix = "SERVERA-ARCHIVE "

// VolumeArchiveMain writes dir as a gzip'd tar to out: regular files, directories and symlinks, with
// owners, modes and times; sockets, devices and pipes are skipped. It reports on errOut.
func VolumeArchiveMain(dir string, out, errOut io.Writer) error {
	sum, err := archiveDir(dir, out)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(sum)
	_, err = fmt.Fprintf(errOut, "%s%s\n", summaryPrefix, raw)
	return err
}

func archiveDir(dir string, out io.Writer) (*ArchiveSummary, error) {
	gz, _ := gzip.NewWriterLevel(out, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	sum := &ArchiveSummary{Changed: []string{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if rel == restoreDir {
			return fs.SkipDir // a restore's own, left by one that was broken off
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // removed while walking: it is not part of this backup
			}
			return err
		}
		mode := info.Mode()
		if !mode.IsRegular() && !mode.IsDir() && mode&fs.ModeSymlink == 0 {
			sum.Skipped++
			return nil
		}
		link := ""
		if mode&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if mode.IsDir() {
			hdr.Name += "/"
		}
		hdr.Uname, hdr.Gname = "", "" // ids are what a volume keeps; names belong to an image
		if !mode.IsRegular() {
			return tw.WriteHeader(hdr)
		}
		f, err := os.Open(p)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		defer f.Close()
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		// The header promised hdr.Size bytes: a file that grew is cut there, one that shrank is padded,
		// and either is reported as changed.
		n, err := io.Copy(tw, io.LimitReader(f, hdr.Size))
		if err != nil {
			return err
		}
		if n < hdr.Size {
			if _, err := io.CopyN(tw, zeroReader{}, hdr.Size-n); err != nil {
				return err
			}
		}
		sum.Files++
		sum.Bytes += hdr.Size
		if after, err := os.Lstat(p); err != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) || n < hdr.Size {
			sum.Changed = append(sum.Changed, hdr.Name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	sort.Strings(sum.Changed)
	return sum, nil
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// parseArchiveSummary finds the archiver's summary in what it wrote to stderr.
func parseArchiveSummary(stderr string) (*ArchiveSummary, error) {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if rest, ok := strings.CutPrefix(lines[i], summaryPrefix); ok {
			var s ArchiveSummary
			return &s, json.Unmarshal([]byte(rest), &s)
		}
	}
	return nil, fmt.Errorf("the archiver did not finish: %s", strings.TrimSpace(stderr))
}

// restoreDir holds a restore while it runs, inside the volume, so that the backup takes its place by
// renames and nothing is copied twice: "new" while it is unpacked, "whole" once all of it is there, and
// what the volume held, "old" while that is moved out of the way and "replaced" once it is.
const restoreDir = ".servera-restore"

// VolumeExtractMain replaces what dir holds with a gzip'd tar from in, keeping owners, modes and times.
// What was there stays until the whole archive is unpacked beside it: one that is cut or refused, or a
// full disk, leaves dir as it was. Names must stay inside dir: absolute names, ".." and writing through
// a symlink are refused, and symlinks are made last, so none can redirect a later entry.
func VolumeExtractMain(dir string, in io.Reader) error {
	if err := settleRestore(dir); err != nil {
		return err
	}
	work := filepath.Join(dir, restoreDir)
	fresh := filepath.Join(work, "new")
	var root *tar.Header
	err := os.MkdirAll(fresh, 0o700)
	if err == nil {
		root, err = unpack(fresh, in)
	}
	if err == nil {
		syscall.Sync() // the old files go once the new ones are on the disk, not on their way to it
		err = os.Rename(fresh, filepath.Join(work, "whole"))
	}
	if err != nil {
		_ = os.RemoveAll(work)
		return err
	}
	if err := settleRestore(dir); err != nil {
		return err
	}
	if root != nil {
		applyMeta(dir, root)
	}
	return nil
}

// VolumeSettleMain ends a restore that was broken off (settleRestore).
func VolumeSettleMain(dir string) error { return settleRestore(dir) }

// settleRestore ends the restore that restoreDir holds: a backup that is whole takes the place of what
// is there, also when that was begun and broken off, and one that is not goes. An error leaves dir as
// it was.
func settleRestore(dir string) error {
	work := filepath.Join(dir, restoreDir)
	whole, old, replaced := filepath.Join(work, "whole"), filepath.Join(work, "old"), filepath.Join(work, "replaced")
	is := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	if !is(whole) {
		return os.RemoveAll(work)
	}
	// Not whole any more before it goes: deleted half-way, what is left of it would take the place.
	drop := func() error {
		if err := os.Rename(whole, filepath.Join(work, "new")); err != nil {
			return err
		}
		return os.RemoveAll(work)
	}
	// back undoes; what cannot be put back stays in work rather than being deleted with it.
	back := func(err error) error {
		if berr := moveAll(old, dir); berr != nil {
			return errors.Join(err, fmt.Errorf("what the volume held is in %s: %w", restoreDir, berr))
		}
		return errors.Join(err, drop())
	}
	if !is(replaced) {
		if err := os.MkdirAll(old, 0o700); err != nil {
			return errors.Join(err, drop())
		}
		err := moveAll(dir, old)
		if err == nil {
			err = os.Rename(old, replaced)
		}
		if err != nil {
			return back(err)
		}
	}
	if err := moveAll(whole, dir); err != nil {
		if berr := errors.Join(moveAll(dir, whole), os.Rename(replaced, old)); berr != nil {
			return errors.Join(err, berr)
		}
		return back(err)
	}
	// First the sign that something is to be put in place, then what was replaced.
	if err := os.Remove(whole); err != nil {
		return err
	}
	return os.RemoveAll(work)
}

// moveAll moves everything in from to to, but the folder of the restore itself.
func moveAll(from, to string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == restoreDir {
			continue
		}
		if err := os.Rename(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// archiveNeeds reads a volume backup to its end and says how much room it takes unpacked.
func archiveNeeds(file string) (int64, error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	const block = 4 << 10
	var need int64
	err = eachEntry(f, func(hdr *tar.Header, _ io.Reader) error {
		need += (hdr.Size+block-1)/block*block + block
		return nil
	})
	return need, err
}

// eachEntry reads a gzip'd tar to its end, its checksum included.
func eachEntry(in io.Reader, do func(*tar.Header, io.Reader) error) error {
	gz, err := gzip.NewReader(in)
	if err != nil {
		return fmt.Errorf("not a volume backup: %w", err)
	}
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err == nil {
			err = do(hdr, tr)
		}
		if err != nil {
			return err
		}
	}
	_, err = io.Copy(io.Discard, gz)
	return err
}

// unpack writes an archive into dir. root is the archived folder's own entry, where there is one: an
// archive from elsewhere has it (a volume that a move brings), a backup does not.
func unpack(dir string, in io.Reader) (root *tar.Header, err error) {
	type later struct {
		hdr  *tar.Header
		dest string
	}
	var links []later
	var dirs []later
	if err := eachEntry(in, func(hdr *tar.Header, r io.Reader) error {
		if hdr.Typeflag == tar.TypeDir && (hdr.Name == "./" || hdr.Name == ".") {
			root = hdr
			return nil
		}
		dest, err := safeJoin(dir, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o700); err != nil {
				return err
			}
			dirs = append(dirs, later{hdr, dest})
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, r); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			applyMeta(dest, hdr)
		case tar.TypeSymlink:
			links = append(links, later{hdr, dest})
		default:
			// Nothing else is archived (ADR 0035); an entry of another kind is not ours.
			return fmt.Errorf("unexpected entry %q in the backup", hdr.Name)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, l := range links {
		if err := os.MkdirAll(filepath.Dir(l.dest), 0o755); err != nil {
			return nil, err
		}
		if err := os.Symlink(l.hdr.Linkname, l.dest); err != nil {
			return nil, err
		}
		_ = os.Lchown(l.dest, l.hdr.Uid, l.hdr.Gid)
	}
	// Directories last, deepest first: writing their files changed their times.
	for i := len(dirs) - 1; i >= 0; i-- {
		applyMeta(dirs[i].dest, dirs[i].hdr)
	}
	return root, nil
}

// safeJoin places an archive name inside dir, refusing names that leave it, and refusing a path
// through a symlink already extracted (symlinks come last, so there are none, but a crafted archive
// may try).
func safeJoin(dir, name string) (string, error) {
	clean := path.Clean("/" + name)
	if strings.HasPrefix(name, "/") || clean == "/" || strings.Contains("/"+name+"/", "/../") {
		return "", fmt.Errorf("refusing %q: it would be written outside the volume", name)
	}
	dest := filepath.Join(dir, filepath.FromSlash(clean))
	for p := filepath.Dir(dest); len(p) > len(dir); p = filepath.Dir(p) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing %q: it goes through a symlink", name)
		}
	}
	return dest, nil
}

func applyMeta(p string, hdr *tar.Header) {
	_ = os.Lchown(p, hdr.Uid, hdr.Gid)
	_ = os.Chmod(p, hdr.FileInfo().Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
	mt := hdr.ModTime
	if mt.IsZero() {
		mt = time.Now()
	}
	_ = os.Chtimes(p, mt, mt)
}
