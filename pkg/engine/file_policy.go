package engine

// file_policy.go — which local files a query may read. From the CLI a
// query reads what the user running it can. A query served over HTTP
// (Serving) comes from a client, so its file sources (csv(), json(),
// ndjson(), parquet(), arrow(), vortex(), externaldata and
// infer_storage_schema with a path, .ingest into and .chunk-file) may
// read only under the folders listed in server.files, and nothing when
// none are listed. Symbolic links are resolved first, so a link inside
// an allowed folder cannot reach outside it.

import (
	"fmt"
	"path/filepath"
	"strings"
)

// checkFileRead returns an error unless this engine may read path.
func (e *Engine) checkFileRead(path string) error {
	if !e.Serving {
		return nil
	}
	if len(e.FileRoots) == 0 {
		return fmt.Errorf("reading local files is disabled for queries served over HTTP: " +
			"list the folders served queries may read under server.files in gokql.yaml")
	}
	target, err := resolvePath(strings.TrimPrefix(path, "file://"))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for _, root := range e.FileRoots {
		r, err := resolvePath(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(r, target); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
	}
	return fmt.Errorf("%s is outside the folders served queries may read (server.files in gokql.yaml)", path)
}

// resolvePath makes p absolute and resolves symbolic links.
func resolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}
