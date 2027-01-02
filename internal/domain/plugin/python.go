package plugin

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// pythonModules are the top-level modules of Python's standard library, in
// version 3.13, without those only its own modules import.
var pythonModules = func() map[string]bool {
	m := map[string]bool{}
	for name := range strings.FieldsSeq(`__future__ _thread abc antigravity argparse array ast asyncio atexit base64 bdb
		binascii bisect builtins bz2 cProfile calendar cmath cmd code codecs codeop collections colorsys compileall concurrent
		configparser contextlib contextvars copy copyreg csv ctypes curses dataclasses datetime dbm decimal difflib dis doctest
		email encodings ensurepip enum errno faulthandler fcntl filecmp fileinput fnmatch fractions ftplib functools gc
		genericpath getopt getpass gettext glob graphlib grp gzip hashlib heapq hmac html http idlelib imaplib importlib inspect
		io ipaddress itertools json keyword linecache locale logging lzma mailbox marshal math mimetypes mmap modulefinder msvcrt
		multiprocessing netrc nt ntpath nturl2path numbers opcode operator optparse os pathlib pdb pickle pickletools pkgutil
		platform plistlib poplib posix posixpath pprint profile pstats pty pwd py_compile pyclbr pydoc pydoc_data pyexpat queue
		quopri random re readline reprlib resource rlcompleter runpy sched secrets select selectors shelve shlex shutil signal
		site smtplib socket socketserver sqlite3 sre_compile sre_constants sre_parse ssl stat statistics string stringprep struct
		subprocess symtable sys sysconfig syslog tabnanny tarfile tempfile termios textwrap this threading time timeit tkinter
		token tokenize tomllib trace traceback tracemalloc tty turtle turtledemo types typing unicodedata unittest urllib uuid
		venv warnings wave weakref webbrowser winreg winsound wsgiref xml xmlrpc zipapp zipfile zipimport zlib zoneinfo`) {
		m[name] = true
	}
	return m
}()

// localModules are the modules that a package's own scripts may name: its
// scripts and the directories they are in.
func localModules(files []FileData) map[string]bool {
	m := map[string]bool{}
	for _, f := range files {
		if path.Ext(f.Path) != scriptType {
			continue
		}
		for p := range strings.SplitSeq(strings.TrimSuffix(f.Path, scriptType), "/") {
			m[p] = true
		}
	}
	return m
}

// checkImports finds the modules a script imports and will not find.
func checkImports(name, source string, local map[string]bool, modules []string) []Finding {
	var found []Finding
	seen := map[string]bool{}
	for _, i := range pythonImports(source) {
		if seen[i.module] || pythonModules[i.module] || local[i.module] || slices.Contains(modules, i.module) {
			continue
		}
		seen[i.module] = true
		if len(found) == maxDetailsPerCheck {
			break
		}
		found = append(found, Finding{Code: FindingModule, Path: name, Detail: fmt.Sprintf("line %d: %s", i.line, shownPath(i.module))})
	}
	return found
}

type pythonImport struct {
	module string // the top-level one
	line   int
}

var (
	importStatement = regexp.MustCompile(`^import\s+(.+)$`)
	fromStatement   = regexp.MustCompile(`^from\s+([^\s.][^\s.]*)[^\s]*\s*import\b`)
)

// pythonImports lists the absolute imports of a script. It reads statements
// without parsing them: an import may follow a colon or a semicolon, and its
// text in a string or a comment is none.
func pythonImports(source string) []pythonImport {
	var out []pythonImport
	for _, s := range pythonStatements(source) {
		if m := fromStatement.FindStringSubmatch(s.text); m != nil {
			out = append(out, pythonImport{module: m[1], line: s.line})
			continue
		}
		m := importStatement.FindStringSubmatch(s.text)
		if m == nil {
			continue
		}
		for name := range strings.SplitSeq(m[1], ",") {
			name, _, _ = strings.Cut(strings.TrimSpace(name), " ")
			if name, _, _ = strings.Cut(name, "."); name != "" {
				out = append(out, pythonImport{module: name, line: s.line})
			}
		}
	}
	return out
}

type pythonStatement struct {
	text string
	line int
}

// pythonStatements splits a script into simple statements, with strings cut
// down to quotes, comments left out and lines that go on joined.
func pythonStatements(source string) []pythonStatement {
	source = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.TrimPrefix(source, "\uFEFF"))
	var out []pythonStatement
	var b strings.Builder
	line, start, depth := 1, 1, 0
	end := func() {
		if text := strings.TrimSpace(b.String()); text != "" {
			out = append(out, pythonStatement{text: text, line: start})
		}
		b.Reset()
		start = line
	}
	for i := 0; i < len(source); i++ {
		switch c := source[i]; c {
		case '#':
			if n := strings.IndexByte(source[i:], '\n'); n >= 0 {
				i += n - 1
			} else {
				i = len(source)
			}
		case '\'', '"':
			n := pythonString(source[i:])
			line += strings.Count(source[i:i+n], "\n")
			b.WriteString(`""`)
			i += n - 1
		case '\\':
			if i+1 < len(source) && source[i+1] == '\n' {
				i++
				line++
				b.WriteByte(' ')
			} else {
				b.WriteByte(c)
			}
		case '\n':
			line++
			if depth > 0 {
				b.WriteByte(' ')
			} else {
				end()
			}
		case ';', ':':
			if depth > 0 {
				b.WriteByte(c)
			} else {
				end()
			}
		case '(', '[', '{':
			depth++
			b.WriteByte(c)
		case ')', ']', '}':
			depth = max(depth-1, 0)
			b.WriteByte(c)
		case '\t', '\f':
			b.WriteByte(' ')
		default:
			if b.Len() == 0 {
				start = line
			}
			b.WriteByte(c)
		}
	}
	end()
	return out
}

// pythonString returns the length of the string literal that s starts with.
// One that is not closed ends with its line, or with s when it has three
// quotes.
func pythonString(s string) int {
	quote := s[:1]
	if strings.HasPrefix(s, strings.Repeat(quote, 3)) {
		quote = s[:3]
	}
	for i := len(quote); i < len(s); i++ {
		switch {
		case s[i] == '\\':
			i++
		case strings.HasPrefix(s[i:], quote):
			return i + len(quote)
		case s[i] == '\n' && len(quote) == 1:
			return i
		}
	}
	return len(s)
}
