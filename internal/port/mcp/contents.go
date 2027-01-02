package mcp

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/port/rpc"
	"github.com/luminyra/trans"
)

// content is a content plugin that a machine may read, without its files'
// bytes. Everything but the IDs and the flags was written by its publisher.
type content struct {
	PluginID string `json:"pluginId"`
	Name     string `json:"name"`
	// Description is the one of SKILL.md, which says when to use it.
	Description string        `json:"description"`
	Version     string        `json:"version"`
	Digest      string        `json:"digest"`
	Official    bool          `json:"official"`
	Verified    bool          `json:"verified"`
	Publisher   string        `json:"publisher"`
	HasScripts  bool          `json:"hasScripts"`
	Files       []contentFile `json:"files"`
}

type contentFile struct {
	Path string `json:"path"`
	Size int    `json:"size"`
}

// contentPackage is a content plugin with its files.
type contentPackage struct {
	PluginID string        `json:"pluginId"`
	Version  string        `json:"version"`
	Digest   string        `json:"digest"`
	Files    []contentData `json:"files"`
}

type contentData struct {
	Path string `json:"path"`
	Data []byte `json:"data"` // base64
}

// contents lists the content plugins that the machine may read now.
func (h Handler) contents(w http.ResponseWriter, r *http.Request) {
	c, ok := h.machine(w, r)
	if !ok {
		return
	}
	list, err := h.Plugins.Contents(r.Context(), c)
	if err != nil {
		h.contentError(w, r, err)
		return
	}
	out := struct {
		Contents []content `json:"contents"`
	}{Contents: make([]content, len(list))}
	for i, v := range list {
		m := v.Manifest
		x := content{PluginID: v.PluginID, Name: m.Name, Description: m.Description, Version: v.Version, Digest: v.PackageDigest,
			Official: v.Publisher.Official, Verified: v.Publisher.Verified, Publisher: v.Publisher.Name, HasScripts: m.HasScripts(),
			Files: make([]contentFile, len(m.Files))}
		for j, f := range m.Files {
			x.Files[j] = contentFile{Path: f.Path, Size: f.Size}
		}
		out.Contents[i] = x
	}
	h.write(w, r, out)
}

// content returns the files of one of them. With a digest, it answers only
// for the version that the machine listed.
func (h Handler) content(w http.ResponseWriter, r *http.Request) {
	c, ok := h.machine(w, r)
	if !ok {
		return
	}
	v, files, err := h.Plugins.ContentFiles(r.Context(), c, r.PathValue("plugin"), r.URL.Query().Get("digest"))
	if err != nil {
		h.contentError(w, r, err)
		return
	}
	out := contentPackage{PluginID: v.PluginID, Version: v.Version, Digest: v.PackageDigest, Files: make([]contentData, len(files))}
	for i, f := range files {
		out.Files[i] = contentData{Path: f.Path, Data: f.Data}
	}
	h.write(w, r, out)
}

func (h Handler) contentError(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, plugin.ErrNotFound) && !errors.Is(err, plugin.ErrConflict) {
		h.Logger.ErrorContext(r.Context(), "machine contents", slog.Any("error", err))
	}
	trans.WriteError(w, r, rpc.PublicError(err))
}

func (h Handler) write(w http.ResponseWriter, r *http.Request, v any) {
	if err := trans.WriteJSON(w, http.StatusOK, v); err != nil {
		h.Logger.WarnContext(r.Context(), "write machine contents", slog.Any("error", err))
	}
}
