package source

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/aaronjheng/skl/internal/atomicfile"
)

var (
	errArchiveFileLimit = errors.New("archive holds too many files")
	errArchiveTooBig    = errors.New("archive exceeds size limit")
	errUnsafePath       = errors.New("unsafe archive path")
)

// extractZip unpacks a zip stream into dir with zip-slip and size guards.
func extractZip(reader io.Reader, contentLength int64, dir string) error {
	// archive/zip needs Seek; buffer the download into memory first.
	body, err := readBounded(reader, contentLength)
	if err != nil {
		return err
	}

	archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		return fmt.Errorf("open zip archive: %w", err)
	}

	if len(archive.File) > maxArchiveFiles {
		return fmt.Errorf("%w: %d files (limit %d)", errArchiveFileLimit, len(archive.File), maxArchiveFiles)
	}

	out := &extractor{dir: dir}

	for _, file := range archive.File {
		err := extractZipMember(out, file)
		if err != nil {
			return err
		}
	}

	return nil
}

func extractZipMember(out *extractor, file *zip.File) error {
	name, err := safeArchivePath(file.Name)
	if err != nil {
		return err
	}

	if name == "" || file.FileInfo().IsDir() {
		return nil
	}

	member, err := file.Open()
	if err != nil {
		return fmt.Errorf("open %s: %w", file.Name, err)
	}

	defer member.Close()

	err = out.write(member, name, file.Mode())
	if err != nil {
		return fmt.Errorf("extract %s: %w", file.Name, err)
	}

	return nil
}

// extractTar unpacks a gzip'd or plain tar stream into dir with guards.
func extractTar(reader io.Reader, dir string) error {
	body, err := readBounded(reader, -1)
	if err != nil {
		return err
	}

	tarReader, closeGzip := openTar(body)
	defer closeGzip()

	out := &extractor{dir: dir}

	return unpackTar(out, tarReader)
}

// openTar wraps the body in a gzip reader when it decompresses, falling back
// to a plain tar stream otherwise.
func openTar(body []byte) (*tar.Reader, func()) {
	gzipReader, gzipErr := gzip.NewReader(bytes.NewReader(body))
	if gzipErr != nil {
		return tar.NewReader(bytes.NewReader(body)), func() {}
	}

	return tar.NewReader(gzipReader), func() { _ = gzipReader.Close() }
}

func unpackTar(out *extractor, tarReader *tar.Reader) error {
	files := 0

	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read tar archive: %w", err)
		}

		files++

		err = unpackTarMember(out, tarReader, header, files)
		if err != nil {
			return err
		}
	}
}

func unpackTarMember(out *extractor, tarReader *tar.Reader, header *tar.Header, files int) error {
	if files > maxArchiveFiles {
		return fmt.Errorf("%w: more than %d files", errArchiveFileLimit, maxArchiveFiles)
	}

	name, err := safeArchivePath(header.Name)
	if err != nil {
		return err
	}

	if name == "" {
		return nil
	}

	switch header.Typeflag {
	case tar.TypeDir:
		err = out.mkdir(name)
		if err != nil {
			return fmt.Errorf("mkdir %s: %w", name, err)
		}

		return nil
	case tar.TypeReg:
		err = out.write(tarReader, name, header.FileInfo().Mode())
		if err != nil {
			return fmt.Errorf("extract %s: %w", header.Name, err)
		}

		return nil
	default:
		// Skip symlinks, hardlinks, devices, and other node types.
		return nil
	}
}

// extractor writes archive members under a root with a cumulative size budget.
type extractor struct {
	dir   string
	total int64
}

func (e *extractor) mkdir(name string) error {
	err := os.MkdirAll(filepath.Join(e.dir, filepath.FromSlash(name)), atomicfile.DirPerm)
	if err != nil {
		return fmt.Errorf("create directory: %w", err)
	}

	return nil
}

func (e *extractor) write(reader io.Reader, name string, mode fs.FileMode) error {
	target := filepath.Join(e.dir, filepath.FromSlash(name))

	err := os.MkdirAll(filepath.Dir(target), atomicfile.DirPerm)
	if err != nil {
		return fmt.Errorf("create directory: %w", err)
	}

	content, err := e.readMember(reader)
	if err != nil {
		return err
	}

	fileMode := mode.Perm()
	if fileMode == 0 {
		fileMode = atomicfile.FilePerm
	}

	err = os.WriteFile(target, content, fileMode)
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	return nil
}

// readMember reads one archive member within the cumulative size budget.
func (e *extractor) readMember(reader io.Reader) ([]byte, error) {
	limited := io.LimitReader(reader, maxUnpackedBytes-e.total+1)

	content, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read member: %w", err)
	}

	e.total += int64(len(content))
	if e.total > maxUnpackedBytes {
		return nil, fmt.Errorf("%w: unpacks beyond %d bytes", errArchiveTooBig, maxUnpackedBytes)
	}

	return content, nil
}

// rawSkillFileName is the file name written for hosted raw SKILL.md URLs.
const rawSkillFileName = "SKILL.md"

// rawSkillFileMode is the file mode for written raw SKILL.md files.
const rawSkillFileMode = 0o600

// writeRawSkill stores a hosted raw SKILL.md verbatim in dir.
func writeRawSkill(reader io.Reader, contentLength int64, dir string) error {
	body, err := readBounded(reader, contentLength)
	if err != nil {
		return err
	}

	err = os.WriteFile(filepath.Join(dir, rawSkillFileName), body, rawSkillFileMode)
	if err != nil {
		return fmt.Errorf("write %s: %w", rawSkillFileName, err)
	}

	return nil
}

// readBounded reads at most maxArchiveBytes from reader; pass contentLength as
// a cheap pre-check when known (-1 for unknown).
func readBounded(reader io.Reader, contentLength int64) ([]byte, error) {
	if contentLength > maxArchiveBytes {
		return nil, fmt.Errorf("%w: %d bytes (limit %d)", errArchiveTooBig, contentLength, maxArchiveBytes)
	}

	content, err := io.ReadAll(io.LimitReader(reader, maxArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("download archive: %w", err)
	}

	if int64(len(content)) > maxArchiveBytes {
		return nil, fmt.Errorf("%w: %d bytes (limit %d)", errArchiveTooBig, len(content), maxArchiveBytes)
	}

	return content, nil
}

// safeArchivePath normalizes an archive member name and rejects escapes.
func safeArchivePath(name string) (string, error) {
	clean := path.Clean(strings.ReplaceAll(name, `\`, "/"))
	if clean == "." {
		return "", nil
	}

	if path.IsAbs(clean) || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q", errUnsafePath, name)
	}

	return clean, nil
}
