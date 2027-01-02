package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // registers JPEG for image.DecodeConfig
	_ "image/png"  // registers PNG for image.DecodeConfig
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/luminyra/codec/yaml"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// The bounds of a content package.
const (
	MaxContentFiles = 200
	// MaxContentBytes is the most that the files take together, which an app
	// may lower.
	MaxContentBytes    = 4 << 20
	maxContentPath     = 150
	maxSkillBytes      = 32 << 10
	maxDescription     = 500
	maxIconBytes       = 64 << 10
	maxExpansion       = 200 // how many times an archive may grow
	maxDetailsPerCheck = 20
)

// SkillFile holds a content package's instructions, after a front matter
// with its name and description.
const SkillFile = "SKILL.md"

const (
	scriptsDir = "scripts"
	scriptType = ".py"
)

// contentTypes are the types of files that each directory of a content
// package may hold.
var contentTypes = map[string][]string{
	"references": {".md", ".txt", ".csv", ".json"},
	scriptsDir:   {scriptType},
	"assets":     {".md", ".txt", ".csv", ".json", ".png", ".jpg", ".jpeg", ".xlsx", ".docx", ".pptx", ".pdf"},
}

// The codes of findings.
const (
	FindingNoSkill    = "no_skill_md"
	FindingMatter     = "front_matter"
	FindingTooLarge   = "too_large"
	FindingTooMany    = "too_many_files"
	FindingPath       = "path"
	FindingType       = "file_type"
	FindingHidden     = "hidden_text"
	FindingSecret     = "secret"
	FindingModule     = "module"
	FindingMacro      = "macro"
	FindingUnverified = "scripts_need_verified"
	FindingName       = "name_reserved"
)

// Finding is a reason why a content package cannot be submitted.
type Finding struct {
	Code string
	// Path is the file it is about, or empty.
	Path   string
	Detail string
}

// File describes a file of a content version.
type File struct {
	Path   string `json:"path"`
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
}

// Text reports whether the file is text, as its type says.
func (f File) Text() bool { return textFile(f.Path) }

// FileData is a file of a content package with its bytes.
type FileData struct {
	Path string
	Data []byte
}

// HasScripts reports whether the version brings scripts.
func (m *Manifest) HasScripts() bool {
	return slices.ContainsFunc(m.Files, func(f File) bool { return strings.HasPrefix(f.Path, scriptsDir+"/") })
}

// File returns the version's file name.
func (m *Manifest) File(name string) (File, bool) {
	i := slices.IndexFunc(m.Files, func(f File) bool { return f.Path == name })
	if i < 0 {
		return File{}, false
	}
	return m.Files[i], true
}

// Describe lists files, sorted by path, with their sizes and digests.
func Describe(files []FileData) []File {
	out := make([]File, len(files))
	for i, f := range files {
		sum := sha256.Sum256(f.Data)
		out[i] = File{Path: f.Path, Size: len(f.Data), SHA256: hex.EncodeToString(sum[:])}
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// FilesDigest identifies exactly these files, which Describe sorted.
func FilesDigest(files []File) string {
	h := sha256.New()
	for _, f := range files {
		_, _ = fmt.Fprintf(h, "%s\x00%s\n", f.Path, f.SHA256)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PackFiles returns files as a gzipped tarball, as berth keeps them.
func PackFiles(files []FileData) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.Path, Mode: 0o644, Size: int64(len(f.Data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// UnpackFiles reads what PackFiles wrote, and checks that it is files.
func UnpackFiles(tgz []byte, files []File) ([]FileData, error) {
	u := unpacker{max: MaxContentBytes}
	if err := u.tar(tgz); err != nil {
		return nil, err
	}
	if len(u.findings) > 0 || !slices.Equal(Describe(u.files), files) {
		return nil, ErrIntegrity
	}
	return u.files, nil
}

// unpacker reads an archive into memory, within the bounds of a package.
type unpacker struct {
	max      int
	total    int
	files    []FileData
	findings []Finding
	// full is set when the archive is past a bound and was not read on.
	full bool
}

// ReadContent unpacks a content package, a .zip or a .tgz, of at most maxBytes
// unpacked. Without findings it returns the files, whose paths and contents
// CheckContent still has to check.
func ReadContent(archive []byte, maxBytes int) ([]FileData, []Finding, error) {
	u := unpacker{max: maxBytes}
	var err error
	switch {
	case bytes.HasPrefix(archive, []byte("PK\x03\x04")):
		err = u.zip(archive)
	case bytes.HasPrefix(archive, []byte{0x1f, 0x8b}):
		err = u.tar(archive)
	default:
		err = Invalid("archive", "must be a .zip or a .tgz")
	}
	if err != nil {
		return nil, nil, err
	}
	if !u.full && u.total > 1<<20 && u.total/maxExpansion > len(archive) {
		u.stop(FindingTooLarge, fmt.Sprintf("the archive grows more than %d times when it is unpacked", maxExpansion))
	}
	if u.full {
		return nil, u.findings, nil
	}
	return withoutTop(u.files), u.findings, nil
}

func (u *unpacker) stop(code, detail string) {
	u.full = true
	u.findings = []Finding{{Code: code, Detail: detail}}
}

// room reports whether the archive's entry name is a file to read, and there
// is room for one more.
func (u *unpacker) room(name string) bool {
	if ignored(name) {
		return false
	}
	if len(u.files)+len(u.findings) >= MaxContentFiles {
		u.stop(FindingTooMany, tooMany())
		return false
	}
	return true
}

// add keeps the file name, whose bytes r gives, unless it is past the bound.
func (u *unpacker) add(name string, r io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(r, int64(u.max-u.total)+1))
	if err != nil {
		return err
	}
	if u.total += len(data); u.total > u.max {
		u.stop(FindingTooLarge, tooLarge(u.max))
		return nil
	}
	u.files = append(u.files, FileData{Path: name, Data: data})
	return nil
}

func (u *unpacker) refuse(name, detail string) {
	u.findings = append(u.findings, Finding{Code: FindingPath, Path: shownPath(name), Detail: detail})
}

func (u *unpacker) zip(archive []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return Invalid("archive", "is not a .zip that can be read")
	}
	for _, f := range zr.File {
		name := strings.TrimPrefix(f.Name, "./")
		mode := f.Mode()
		if mode.IsDir() || strings.HasSuffix(name, "/") || !u.room(name) {
			if u.full {
				return nil
			}
			continue
		}
		if !mode.IsRegular() {
			u.refuse(name, "is a link or a special file")
			continue
		}
		if f.Flags&1 != 0 {
			return Invalid("archive", "is encrypted")
		}
		r, err := f.Open()
		if err != nil {
			return Invalid("archive", "is not a .zip that can be read")
		}
		err = u.add(name, r)
		if err := errors.Join(err, r.Close()); err != nil {
			return Invalid("archive", "is not a .zip that can be read")
		}
		if u.full {
			return nil
		}
	}
	return nil
}

// tarOverhead is how much an archive may have besides the files that count:
// headers, padding and the files that are ignored.
const tarOverhead = 4 << 20

func (u *unpacker) tar(archive []byte) error {
	broken := Invalid("archive", "is not a .tgz that can be read")
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return broken
	}
	defer func() { _ = gz.Close() }()
	bounded := &io.LimitedReader{R: gz, N: int64(u.max) + tarOverhead}
	tr := tar.NewReader(bounded)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) && bounded.N > 0 {
			return nil
		}
		if err == nil {
			name := strings.TrimPrefix(h.Name, "./")
			switch {
			case h.Typeflag == tar.TypeDir, h.Typeflag == tar.TypeXGlobalHeader, !u.room(name):
			case h.Typeflag != tar.TypeReg:
				u.refuse(name, "is a link or a special file")
			default:
				err = u.add(name, tr)
			}
			if u.full {
				return nil
			}
		}
		if bounded.N <= 0 {
			u.stop(FindingTooLarge, tooLarge(u.max))
			return nil
		}
		if err != nil {
			return broken
		}
	}
}

func tooLarge(limit int) string {
	return fmt.Sprintf("the files take more than %d bytes together", limit)
}

func tooMany() string { return fmt.Sprintf("there are more than %d files", MaxContentFiles) }

// ignored reports whether name is what macOS adds to folders and archives.
func ignored(name string) bool {
	return path.Base(name) == ".DS_Store" || name == "__MACOSX" || strings.HasPrefix(name, "__MACOSX/")
}

// withoutTop strips the one directory that holds every file, as archives of
// a folder have it.
func withoutTop(files []FileData) []FileData {
	if len(files) == 0 {
		return files
	}
	top, _, ok := strings.Cut(files[0].Path, "/")
	if !ok || top == "" || top == ".." || contentTypes[top] != nil || slices.ContainsFunc(files, func(f FileData) bool { return !strings.HasPrefix(f.Path, top+"/") }) {
		return files
	}
	out := make([]FileData, len(files))
	for i, f := range files {
		out[i] = FileData{Path: f.Path[len(top)+1:], Data: f.Data}
	}
	return out
}

// shownPath is a path of an archive as a finding names it.
func shownPath(p string) string {
	p = strings.ToValidUTF8(p, "\uFFFD")
	if len(p) > maxContentPath {
		p = strings.ToValidUTF8(p[:maxContentPath], "") + "…"
	}
	return p
}

// ContentRules are what a publisher and its app allow.
type ContentRules struct {
	// MaxBytes bounds the files together.
	MaxBytes int
	// Scripts says whether the publisher may send scripts.
	Scripts bool
	// Modules are the top-level Python modules that scripts find besides the
	// standard library and their own.
	Modules []string
}

// Content is a package that was checked.
type Content struct {
	// Files are sorted by path.
	Files []FileData
	// Description is the front matter's.
	Description string
}

// CheckContent checks the files of a package and returns every problem it
// has. What it returns beside findings only lists the files it would take.
func CheckContent(files []FileData, rules ContentRules) (Content, []Finding) {
	files = slices.DeleteFunc(slices.Clone(files), func(f FileData) bool { return ignored(f.Path) })
	total := 0
	for _, f := range files {
		total += len(f.Data)
	}
	var found []Finding
	if len(files) > MaxContentFiles {
		found = append(found, Finding{Code: FindingTooMany, Detail: tooMany()})
	}
	if total > rules.MaxBytes {
		found = append(found, Finding{Code: FindingTooLarge, Detail: tooLarge(rules.MaxBytes)})
	}
	if len(found) > 0 {
		return Content{}, found
	}
	slices.SortStableFunc(files, func(a, b FileData) int { return strings.Compare(a.Path, b.Path) })
	files, found = checkPaths(files)
	c := Content{Files: files}
	local := localModules(files)
	skill, scripts := false, false
	for i, f := range files {
		switch {
		case f.Path == SkillFile:
			skill = true
			// Editors on Windows put a byte order mark before the front matter.
			files[i].Data = bytes.TrimPrefix(f.Data, []byte("\uFEFF"))
			f = files[i]
		case strings.HasPrefix(f.Path, scriptsDir+"/"):
			scripts = true
		}
		if why := wrongType(f); why != "" {
			found = append(found, Finding{Code: FindingType, Path: f.Path, Detail: why})
			continue
		}
		if !textFile(f.Path) {
			if hasMacros(f) {
				found = append(found, Finding{Code: FindingMacro, Path: f.Path, Detail: "has macros, or parts that cannot be read"})
			}
			continue
		}
		text := string(f.Data)
		found = append(found, checkText(f.Path, text)...)
		switch {
		case f.Path == SkillFile:
			var more []Finding
			c.Description, more = checkSkill(text)
			found = append(found, more...)
		case path.Ext(f.Path) == scriptType:
			found = append(found, checkImports(f.Path, text, local, rules.Modules)...)
		}
	}
	if !skill {
		found = append(found, Finding{Code: FindingNoSkill, Detail: "the package has no " + SkillFile + " at its top"})
	}
	if scripts && !rules.Scripts {
		found = append(found, Finding{Code: FindingUnverified, Path: scriptsDir, Detail: "only verified publishers send scripts"})
	}
	return c, found
}

// checkPaths returns the files that a package may have, and why it may not
// have the others.
func checkPaths(files []FileData) ([]FileData, []Finding) {
	var found []Finding
	out := make([]FileData, 0, len(files))
	fold := cases.Fold()
	// Where a file system ignores case, or how an accent is written, two
	// paths may be one. A file there cannot be a directory as well.
	taken, dirs := map[string]bool{}, map[string]bool{}
	for _, f := range files {
		key := norm.NFC.String(fold.String(norm.NFC.String(f.Path)))
		code, why := wrongPath(f.Path)
		if code == "" && (taken[key] || dirs[key]) {
			code, why = FindingPath, "is there twice, or differs from another path only in case"
		}
		for dir := path.Dir(key); code == "" && dir != "."; dir = path.Dir(dir) {
			if taken[dir] {
				code, why = FindingPath, "is inside of another file"
			}
		}
		if code != "" {
			found = append(found, Finding{Code: code, Path: shownPath(f.Path), Detail: why})
			continue
		}
		taken[key] = true
		for dir := path.Dir(key); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
		out = append(out, f)
	}
	return out, found
}

func wrongPath(p string) (code, why string) {
	switch {
	case !utf8.ValidString(p):
		return FindingPath, "is not UTF-8"
	case len(p) > maxContentPath:
		return FindingPath, fmt.Sprintf("is longer than %d bytes", maxContentPath)
	case !safePath(p):
		return FindingPath, "must be a plain relative path inside the package"
	case strings.ContainsAny(p, "\t\r\n\f") || hiddenText(p) != nil:
		return FindingPath, "has characters that do not show"
	case p == SkillFile:
		return "", ""
	}
	dir, _, ok := strings.Cut(p, "/")
	types := contentTypes[dir]
	if !ok || types == nil {
		return FindingPath, "only " + SkillFile + ", references/, " + scriptsDir + "/ and assets/ are taken"
	}
	if !slices.Contains(types, path.Ext(p)) {
		return FindingType, dir + "/ takes only " + strings.Join(types, " ")
	}
	return "", ""
}

func textFile(name string) bool {
	switch path.Ext(name) {
	case ".md", ".txt", ".csv", ".json", scriptType:
		return true
	}
	return false
}

// officeDirs are where Office files have their parts, by type.
var officeDirs = map[string]string{".docx": "word/", ".xlsx": "xl/", ".pptx": "ppt/"}

const officeTypes = "[Content_Types].xml"

// wrongType says why a file is not what its type says, or "".
func wrongType(f FileData) string {
	ext := path.Ext(f.Path)
	if textFile(f.Path) {
		if !utf8.Valid(f.Data) {
			return "is not UTF-8 text"
		}
		if ext == ".json" && !json.Valid(bytes.TrimPrefix(f.Data, []byte("\uFEFF"))) {
			return "is not JSON"
		}
		return ""
	}
	ok := false
	switch ext {
	case ".png", ".jpg", ".jpeg":
		want := "jpeg"
		if ext == ".png" {
			want = "png"
		}
		_, format, err := image.DecodeConfig(bytes.NewReader(f.Data))
		ok = err == nil && format == want
	case ".pdf":
		ok = bytes.HasPrefix(f.Data, []byte("%PDF-"))
	case ".docx", ".xlsx", ".pptx":
		zr, err := zip.NewReader(bytes.NewReader(f.Data), int64(len(f.Data)))
		ok = err == nil && isOffice(zr, officeDirs[ext])
	}
	if !ok {
		return "is not a " + ext + " file"
	}
	return ""
}

// isOffice reports whether an archive is an Office file with parts in dir. It
// lists its parts' types once: two lists could say different things.
func isOffice(zr *zip.Reader, dir string) bool {
	types, parts := 0, false
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, officeTypes) {
			types++
		}
		parts = parts || strings.HasPrefix(f.Name, dir)
	}
	return types == 1 && parts
}

// hasMacros reports whether an Office file, which wrongType took, holds VBA
// or Excel 4.0 macros, by its parts' names and types. One whose types cannot
// be read counts as if it did.
func hasMacros(f FileData) bool {
	if officeDirs[path.Ext(f.Path)] == "" {
		return false
	}
	zr, err := zip.NewReader(bytes.NewReader(f.Data), int64(len(f.Data)))
	if err != nil {
		return true
	}
	return slices.ContainsFunc(zr.File, func(part *zip.File) bool {
		name := strings.ToLower(part.Name)
		if strings.Contains(name, "vbaproject") || strings.Contains(name, "macrosheets/") {
			return true
		}
		if !strings.EqualFold(name, officeTypes) {
			return false
		}
		r, err := part.Open()
		if err != nil {
			return true
		}
		defer func() { _ = r.Close() }()
		return macroTypes(io.LimitReader(r, 1<<20))
	})
}

func macroTypes(r io.Reader) bool {
	for d := xml.NewDecoder(r); ; {
		t, err := d.Token()
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil {
			return true
		}
		e, ok := t.(xml.StartElement)
		if !ok {
			continue
		}
		for _, a := range e.Attr {
			v := strings.ToLower(a.Value)
			if strings.Contains(v, "macroenabled") || strings.Contains(v, "vbaproject") || strings.Contains(v, "macrosheet") {
				return true
			}
		}
	}
}

// checkSkill checks SKILL.md and returns its description.
func checkSkill(text string) (string, []Finding) {
	var found []Finding
	matter := func(detail string) {
		found = append(found, Finding{Code: FindingMatter, Path: SkillFile, Detail: detail})
	}
	if len(text) > maxSkillBytes {
		found = append(found, Finding{Code: FindingTooLarge, Path: SkillFile, Detail: fmt.Sprintf("is larger than %d bytes", maxSkillBytes)})
	}
	head, body, ok := splitMatter(text)
	if !ok {
		matter("must start with a front matter between two lines of ---")
		return "", found
	}
	var fields map[string]any
	if err := yaml.Unmarshal([]byte(head), &fields); err != nil {
		matter("the front matter is not simple YAML; put texts that have a colon in quotes")
		return "", found
	}
	name, _ := fields["name"].(string)
	if strings.TrimSpace(name) == "" {
		matter("needs a name")
	}
	description, _ := fields["description"].(string)
	description = strings.Join(strings.Fields(description), " ")
	// YAML has escapes, which hide from the check of the file as it is.
	for _, f := range CheckListing([2]string{"name", strings.Join(strings.Fields(name), " ")}, [2]string{"description", description}) {
		f.Path = SkillFile
		found = append(found, f)
	}
	switch {
	case description == "":
		matter("needs a description")
	case utf8.RuneCountInString(description) > maxDescription:
		matter(fmt.Sprintf("the description is longer than %d characters", maxDescription))
	}
	if strings.TrimSpace(body) == "" {
		matter("has no instructions after the front matter")
	}
	return description, found
}

func splitMatter(text string) (head, body string, ok bool) {
	first, rest, ok := strings.Cut(text, "\n")
	if !ok || strings.TrimRight(first, " \t\r") != "---" {
		return "", "", false
	}
	for at := 0; at < len(rest); {
		line, _, more := strings.Cut(rest[at:], "\n")
		end := at + len(line)
		if more {
			end++
		}
		if strings.TrimRight(line, " \t\r") == "---" {
			return strings.ReplaceAll(rest[:at], "\r\n", "\n"), rest[end:], true
		}
		at = end
	}
	return "", "", false
}

// CheckIcon checks the icon of a content plugin: empty, or a data: URL of a
// small PNG or WebP image, in the one way to write it. Programs differ in what
// else they read, so that an admin might not see what users do.
func CheckIcon(icon string) error {
	if icon == "" {
		return nil
	}
	bad := Invalid("icon", fmt.Sprintf("must be a data: URL of a PNG or WebP image of at most %d bytes", maxIconBytes))
	typ, encoded, ok := strings.Cut(icon, ";base64,")
	if !ok || base64.StdEncoding.DecodedLen(len(encoded)) > maxIconBytes+2 {
		return bad
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) > maxIconBytes || base64.StdEncoding.EncodeToString(data) != encoded {
		return bad
	}
	switch typ {
	case "data:image/png":
		_, format, err := image.DecodeConfig(bytes.NewReader(data))
		ok = err == nil && format == "png"
	case "data:image/webp":
		ok = len(data) > 16 && string(data[:4]) == "RIFF" && string(data[8:15]) == "WEBPVP8"
	default:
		ok = false
	}
	if !ok {
		return bad
	}
	return nil
}

var contentVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// ValidContentVersion reports whether v is a semantic version, without build
// metadata, which has no order.
func ValidContentVersion(v string) bool { return ValidVersion(v) && contentVersion.MatchString(v) }
