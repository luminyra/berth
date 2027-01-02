package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

const skill = "---\nname: minutes\ndescription: Writes the minutes of a meeting.\n---\n# Minutes\nRead the notes first.\n"

var loose = ContentRules{MaxBytes: MaxContentBytes, Scripts: true}

func pack(files ...string) []FileData {
	var out []FileData
	for i := 0; i < len(files); i += 2 {
		out = append(out, FileData{Path: files[i], Data: []byte(files[i+1])})
	}
	return out
}

func codes(found []Finding) string {
	var out []string
	for _, f := range found {
		out = append(out, f.Code+":"+f.Path)
	}
	return strings.Join(out, " ")
}

func pngFile(t testing.TB) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func jpegFile(t testing.TB) string {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func zipOf(t testing.TB, files ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i := 0; i < len(files); i += 2 {
		f, err := w.Create(files[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(files[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tgzOf(t testing.TB, headers ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for _, h := range headers {
		data := []byte(h.Uname) // the tests' way to give a header its data
		h.Uname, h.Size, h.Mode = "", int64(len(data)), 0o644
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func office(t testing.TB, types string, parts ...string) string {
	t.Helper()
	files := []string{"[Content_Types].xml", `<?xml version="1.0"?><Types><Override PartName="/x" ContentType="` + types + `"/></Types>`}
	for _, p := range parts {
		files = append(files, p, "x")
	}
	return string(zipOf(t, files...))
}

func TestContentPackage(t *testing.T) {
	files := pack(
		"scripts/count.py", "import json\nimport helper\n", "scripts/helper.py", "x = 1\n",
		"references/terms.md", "# Terms\n", "references/a/b.json", `{"a":1}`, "references/t.csv", "\uFEFFa,b\n",
		"assets/logo.png", pngFile(t), "assets/p.jpg", jpegFile(t), "assets/d.pdf", "%PDF-1.7\n",
		"assets/t.docx", office(t, "application/xml", "word/document.xml"),
		"SKILL.md", "\uFEFF"+skill, ".DS_Store", "x", "__MACOSX/._SKILL.md", "x")
	c, found := CheckContent(files, loose)
	if len(found) != 0 {
		t.Fatalf("findings %+v", found)
	}
	if c.Description != "Writes the minutes of a meeting." || len(c.Files) != 10 || c.Files[0].Path != "SKILL.md" || string(c.Files[0].Data) != skill {
		t.Fatalf("content %q %d %q", c.Description, len(c.Files), c.Files[0].Data)
	}
	list := Describe(c.Files)
	m := Manifest{Files: list}
	if f, ok := m.File("references/terms.md"); !ok || f.Size != 8 || !f.Text() || !m.HasScripts() {
		t.Fatalf("manifest %+v", m)
	}
	if (&Manifest{Files: list[:1]}).HasScripts() {
		t.Error("SKILL.md is no script")
	}

	// What is kept reads back, and only as what was described.
	tgz, err := PackFiles(c.Files)
	if err != nil {
		t.Fatal(err)
	}
	back, err := UnpackFiles(tgz, list)
	if err != nil || FilesDigest(Describe(back)) != FilesDigest(list) {
		t.Fatalf("unpacked %v", err)
	}
	other := slices.Clone(list)
	other[0].SHA256 = strings.Repeat("0", 64)
	if FilesDigest(other) == FilesDigest(list) {
		t.Error("the digest does not cover the bytes")
	}
	if _, err := UnpackFiles(tgz, other); err == nil {
		t.Error("other files accepted")
	}
}

func TestContentFindings(t *testing.T) {
	many := pack("SKILL.md", skill)
	for i := range MaxContentFiles {
		many = append(many, FileData{Path: fmt.Sprintf("references/%d.md", i)})
	}
	front := func(s string) []FileData { return pack("SKILL.md", s) }
	with := func(files ...string) []FileData { return append(front(skill), pack(files...)...) }
	for name, tc := range map[string]struct {
		files []FileData
		rules ContentRules
		want  string
	}{
		"no skill":          {pack("references/a.md", "x"), loose, "no_skill_md:"},
		"skill in lower":    {pack("skill.md", skill), loose, "path:skill.md no_skill_md:"},
		"no front matter":   {front("# Hi\n"), loose, "front_matter:SKILL.md"},
		"open front matter": {front("---\nname: a\ndescription: b\n"), loose, "front_matter:SKILL.md"},
		"bad yaml":          {front("---\nname: a\ndescription: Use when: b\n---\nx"), loose, "front_matter:SKILL.md"},
		"every gap":         {front("---\nlicense: MIT\n---\n"), loose, "front_matter:SKILL.md front_matter:SKILL.md front_matter:SKILL.md"},
		"name is a number":  {front("---\nname: 1\ndescription: b\n---\nx"), loose, "front_matter:SKILL.md"},
		"long description":  {front("---\nname: a\ndescription: " + strings.Repeat("字", 501) + "\n---\nx"), loose, "front_matter:SKILL.md"},
		"long skill":        {front(skill + strings.Repeat("x", 32<<10)), loose, "too_large:SKILL.md"},
		"too many":          {many, loose, "too_many_files:"},
		"too large":         {with("references/a.md", strings.Repeat("x", 100)), ContentRules{MaxBytes: 150}, "too_large:"},
		"outside":           {with("../a.md", "x", "/a.md", "x", `references\a.md`, "x", "references/./a.md", "x"), loose, "path:../a.md path:/a.md path:references/./a.md path:references\\a.md"},
		"elsewhere":         {with("README.md", "x", "src/a.py", "x"), loose, "path:README.md path:src/a.py"},
		"wrong types":       {with("scripts/a.sh", "x", "references/a.py", "x", "assets/a.exe", "x"), loose, "file_type:assets/a.exe file_type:references/a.py file_type:scripts/a.sh"},
		"long path":         {with("references/"+strings.Repeat("a", 150)+".md", "x"), loose, "path:references/" + strings.Repeat("a", 139) + "…"},
		"twice":             {with("references/a.md", "x", "references/a.md", "y"), loose, "path:references/a.md"},
		"case":              {with("references/A.md", "x", "references/a.md", "y"), loose, "path:references/a.md"},
		"case of a folder":  {with("references/X/a.md", "x", "references/x/A.md", "y"), loose, "path:references/x/A.md"},
		"file and folder":   {with("references/a.md", "x", "references/a.md/b.md", "y"), loose, "path:references/a.md/b.md"},
		"folder and file":   {with("references/a.md", "x", "references/A.md/b.md", "y"), loose, "path:references/a.md"},
		"hidden path":       {with("references/a\u202e.md", "x"), loose, "path:references/a\u202e.md"},
		"bytes in path":     {with("references/\xff.md", "x"), loose, "path:references/\uFFFD.md"},
		"not text":          {with("references/a.md", "\xff\xfe"), loose, "file_type:references/a.md"},
		"not json":          {with("references/a.json", "{"), loose, "file_type:references/a.json"},
		"not images":        {with("assets/a.png", jpegFile(t), "assets/a.jpg", pngFile(t), "assets/a.pdf", "MZ"), loose, "file_type:assets/a.jpg file_type:assets/a.pdf file_type:assets/a.png"},
		"not office":        {with("assets/a.docx", "PK", "assets/a.xlsx", office(t, "x", "word/a.xml")), loose, "file_type:assets/a.docx file_type:assets/a.xlsx"},
		"two type lists":    {with("assets/a.docx", string(zipOf(t, "[Content_Types].xml", "<a/>", "[content_types].xml", "<a/>", "word/a", ""))), loose, "file_type:assets/a.docx"},
		"vba":               {with("assets/a.docx", office(t, "x", "word/vbaProject.bin")), loose, "macro:assets/a.docx"},
		"macro type":        {with("assets/a.xlsx", office(t, "application/vnd.ms-excel.sheet.macro&#69;nabled.main+xml", "xl/a")), loose, "macro:assets/a.xlsx"},
		"old macros":        {with("assets/a.xlsx", office(t, "x", "xl/macrosheets/s.xml")), loose, "macro:assets/a.xlsx"},
		"mark of an editor": {with("references/a.md", "\uFEFFok"), loose, ""},
		"hidden text":       {with("references/a.md", "ok\nev\u202eil"), loose, "hidden_text:references/a.md"},
		"escaped text":      {front("---\nname: a\ndescription: \"b\\U000E0069\\x1b\"\n---\nx"), loose, "hidden_text:SKILL.md"},
		"escaped name":      {front("---\nname: \"\\uFEFFa\"\ndescription: b\n---\nx"), loose, "hidden_text:SKILL.md"},
		"escaped secret":    {front("---\nname: a\ndescription: \"\\x41KIA" + strings.Repeat("A", 16) + "\"\n---\nx"), loose, "secret:SKILL.md"},
		"secret":            {with("references/a.md", "-----BEGIN RSA PRIVATE KEY-----"), loose, "secret:references/a.md"},
		"module":            {with("scripts/a.py", "import numpy"), loose, "module:scripts/a.py"},
		"known module":      {with("scripts/a.py", "import numpy"), ContentRules{MaxBytes: 1 << 20, Scripts: true, Modules: []string{"numpy"}}, ""},
		"unverified":        {with("scripts/a.py", "import os"), ContentRules{MaxBytes: 1 << 20}, "scripts_need_verified:scripts"},
		"everything":        {append(front("x"), pack("a", "", "scripts/a.py", "import x\n# AKIA"+strings.Repeat("A", 16))...), ContentRules{MaxBytes: 1 << 20}, "path:a front_matter:SKILL.md secret:scripts/a.py module:scripts/a.py scripts_need_verified:scripts"},
	} {
		if _, found := CheckContent(tc.files, tc.rules); codes(found) != tc.want {
			t.Errorf("%s: %q, want %q", name, codes(found), tc.want)
		}
	}
}

func TestReadContent(t *testing.T) {
	for name, archive := range map[string][]byte{
		"zip":            zipOf(t, "SKILL.md", skill, "references/a.md", "x"),
		"zip with a top": zipOf(t, "minutes/SKILL.md", skill, "minutes/references/a.md", "x", "__MACOSX/minutes/._SKILL.md", "x", "minutes/.DS_Store", "x"),
		"tgz":            tgzOf(t, tar.Header{Name: "./", Typeflag: tar.TypeDir}, tar.Header{Name: "./SKILL.md", Uname: skill}, tar.Header{Name: "./references/a.md", Uname: "x"}),
		"tgz with a top": tgzOf(t, tar.Header{Name: "m/SKILL.md", Uname: skill}, tar.Header{Name: "m/references/a.md", Uname: "x"}),
	} {
		files, found, err := ReadContent(archive, MaxContentBytes)
		if err != nil || len(found) != 0 || len(files) != 2 || files[0].Path != "SKILL.md" || files[1].Path != "references/a.md" {
			t.Errorf("%s: %+v %+v %v", name, files, found, err)
		}
	}
	// A folder that a package may have is not one around it.
	if files, _, _ := ReadContent(zipOf(t, "references/a.md", "x"), 100); len(files) != 1 || files[0].Path != "references/a.md" {
		t.Errorf("stripped references/: %+v", files)
	}

	var links bytes.Buffer
	w := zip.NewWriter(&links)
	h := &zip.FileHeader{Name: "references/a.md"}
	h.SetMode(fs.ModeSymlink | 0o777)
	if f, err := w.CreateHeader(h); err != nil {
		t.Fatal(err)
	} else if _, err := f.Write([]byte("/etc/passwd")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	many := make([]string, 0, 2*MaxContentFiles+2)
	for i := range MaxContentFiles + 1 {
		many = append(many, fmt.Sprintf("references/%d.md", i), "")
	}
	zeros := strings.Repeat("\x00", MaxContentBytes)
	for name, tc := range map[string]struct {
		archive []byte
		max     int
		want    string
	}{
		"zip link":         {links.Bytes(), MaxContentBytes, "path:references/a.md"},
		"tar symlink":      {tgzOf(t, tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}), MaxContentBytes, "path:a"},
		"tar hard link":    {tgzOf(t, tar.Header{Name: "a", Typeflag: tar.TypeLink, Linkname: "b"}), MaxContentBytes, "path:a"},
		"tar device":       {tgzOf(t, tar.Header{Name: "a", Typeflag: tar.TypeChar}), MaxContentBytes, "path:a"},
		"zip of too many":  {zipOf(t, many...), MaxContentBytes, "too_many_files:"},
		"zip too large":    {zipOf(t, "a", zeros, "b", "x"), MaxContentBytes, "too_large:"},
		"tgz too large":    {tgzOf(t, tar.Header{Name: "a", Uname: zeros}, tar.Header{Name: "b", Uname: "x"}), MaxContentBytes, "too_large:"},
		"the app's limit":  {zipOf(t, "a", "12345"), 4, "too_large:"},
		"ignored but huge": {tgzOf(t, tar.Header{Name: "__MACOSX/a", Uname: zeros}, tar.Header{Name: "__MACOSX/b", Uname: zeros}, tar.Header{Name: "__MACOSX/c", Uname: zeros}), MaxContentBytes, "too_large:"},
		"ratio":            {zipOf(t, "a", zeros), MaxContentBytes, "too_large:"},
	} {
		files, found, err := ReadContent(tc.archive, tc.max)
		if err != nil || codes(found) != tc.want || strings.HasPrefix(tc.want, "too_") && files != nil {
			t.Errorf("%s: %q, want %q, %v", name, codes(found), tc.want, err)
		}
	}

	whole := zipOf(t, "SKILL.md", skill)
	broken := bytes.Clone(whole)
	broken[45] ^= 0xff // in the compressed data
	for name, archive := range map[string][]byte{
		"text": []byte("hello"), "cut zip": whole[:len(whole)-30], "broken zip": broken,
		"cut tgz": tgzOf(t, tar.Header{Name: "SKILL.md", Uname: skill})[:60], "a zip's head alone": []byte("PK\x03\x04"),
	} {
		if _, _, err := ReadContent(archive, MaxContentBytes); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

func TestHiddenText(t *testing.T) {
	for _, ok := range []string{
		"plain\ttext\r\n", "中文，标点。", "👩‍💻 👨🏽‍🚀 🏳️‍🌈 ❤️ ℹ️ 1️⃣ ™️", "می‌خواهم", "क्‍ष", "שלום\u200f!", "葛\U000E0100", "ไทย\u200bไทย", "é e\u0301",
	} {
		if at := hiddenText(ok); at != nil {
			t.Errorf("%q: %v", ok, at)
		}
	}
	for _, bad := range []string{
		"a\u200bb", "a\u200db", "a\u200cb", "a\u2060b", "a\u00adb", "x\u202ey", "x\u2066y", "a\u200eb", "tag\U000E0041", "a\ufe0fb", "a\ufe01", "❤\ufe0f\ufe0f",
		"葛\U000E0100\U000E0101", "a\U000E0100", "mid\uFEFFdle", "\uFEFFstart", "\u3164", "\x1b[31m", "nul\x00", "\u0085", "a\u2028b", "🏴\U000E0067\U000E007F", "👩\u200d x",
	} {
		if hiddenText(bad) == nil {
			t.Errorf("%q passes", bad)
		}
	}
	if at := hiddenText("a\nb\u202ec"); len(at) != 1 || at[0] != "line 2: U+202E" {
		t.Errorf("at %v", at)
	}
	if at := hiddenText(strings.Repeat("\u200b", 1000)); len(at) != maxDetailsPerCheck+1 {
		t.Errorf("%d details", len(at))
	}
}

func TestSecrets(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a1", n/2) }
	for _, s := range []string{
		"-----BEGIN PRIVATE KEY-----", "-----BEGIN PGP PRIVATE KEY BLOCK-----", "AKIA" + strings.Repeat("Z", 16), "LTAI" + a(16), "ghp_" + a(36), "github_pat_" + a(60),
		"xoxb-" + a(20), "sk_live_" + a(24), "sk-" + a(32), "sk-ant-api03-" + a(40), "sk-proj-" + a(40), "AIza" + a(34) + "x", "hf_" + a(34), "npm_" + a(36), "glpat-" + a(20), "whsec_" + a(32),
	} {
		found := checkText("a", "x\nkey="+s)
		if codes(found) != "secret:a" || !strings.HasPrefix(found[0].Detail, "line 2: ") || strings.Contains(found[0].Detail, s) {
			t.Errorf("%q: %+v", s[:8], found)
		}
	}
	for _, s := range []string{"task-" + a(40), "sk-learn-pipeline-with-a-very-long-name-here", "AKIA", "-----BEGIN PUBLIC KEY-----", "ghp_short"} {
		if found := checkText("a", s); len(found) != 0 {
			t.Errorf("%q: %+v", s, found)
		}
	}
}

func TestPythonImports(t *testing.T) {
	for source, want := range map[string]string{
		"import os, numpy as np, a.b":                           "1:os 1:numpy 1:a",
		"from numpy.linalg import (\n  norm,\n  inv)\nimport x": "1:numpy 4:x",
		"from . import a\nfrom .b import c\nfrom ..d import e":  "",
		"if True: import x; import y\nelse: from z import q":    "1:x 1:y 2:z",
		"try:\n    import x\nexcept ImportError:\n\tpass":       "2:x",
		"import \\\n  x": "1:x",
		"# import a\nx = 'import b'\n'''\nimport c\n'''\nr'\\\\' ; import d": "6:d",
		"x = {\n 'a': 1,\n}\nimport y":                                       "4:y",
		"raise A from b\nyield from c\nimportant = 1\nfrom_x = 2":            "",
		"s = 'open\nimport x":                                                "2:x",
		"import a\rimport b\r\nimport c":                                     "1:a 2:b 3:c",
		"f'{x[\"a\"]}'; import z":                                            "1:z",
		"\"\"\"never closed\nimport x":                                       "",
		"def f():\n  import\tx":                                              "2:x",
	} {
		var got []string
		for _, i := range pythonImports(source) {
			got = append(got, fmt.Sprintf("%d:%s", i.line, i.module))
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q: %q, want %q", source, got, want)
		}
	}
	local := localModules(pack("scripts/lib/util.py", "", "scripts/main.py", "", "references/x.md", ""))
	found := checkImports("a", "from __future__ import annotations\nimport lib, util, scripts, cgi, x\nimport x\nimport pandas", local, []string{"pandas"})
	if len(found) != 2 || found[0].Detail != "line 2: cgi" || found[1].Detail != "line 2: x" {
		t.Errorf("%+v", found)
	}
}

func TestIconAndVersion(t *testing.T) {
	url := func(typ, data string) string {
		return "data:image/" + typ + ";base64," + base64.StdEncoding.EncodeToString([]byte(data))
	}
	webp := "RIFF\x10\x00\x00\x00WEBPVP8L\x00\x00\x00\x00"
	for _, ok := range []string{"", url("png", pngFile(t)), url("webp", webp)} {
		if err := CheckIcon(ok); err != nil {
			t.Errorf("%.30q: %v", ok, err)
		}
	}
	// What Go reads as well, and a browser may not.
	line, spare := strings.Replace(url("png", pngFile(t)), ",iVBO", ",iVBO\n", 1), strings.TrimSuffix(url("webp", webp), "A=")+"B="
	for _, bad := range []string{line, spare, strings.ReplaceAll(line, "\n", "\r"), "https://x.test/a.png", url("svg+xml", "<svg/>"), url("png", webp), url("webp", pngFile(t)), url("png", ""), "data:image/png;base64,!!", url("png", pngFile(t)+strings.Repeat("x", 64<<10))} {
		if CheckIcon(bad) == nil {
			t.Errorf("%.30q accepted", bad)
		}
	}
	for _, ok := range []string{"0.1.0", "1.0.0-rc.1", "10.20.30"} {
		if !ValidContentVersion(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "1", "1.0", "v1.0.0", "01.0.0", "1.0.0+a", "1.0.0-", "1.0.0/..", "1.0.9999999999"} {
		if ValidContentVersion(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func BenchmarkCheckContent(b *testing.B) {
	// The costliest package: one line of characters that all need a look.
	files := pack("SKILL.md", skill, "references/a.md", strings.Repeat("\u200f", 1<<20)+"ש")
	for b.Loop() {
		CheckContent(files, loose)
	}
}
