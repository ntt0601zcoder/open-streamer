package config

import (
	"fmt"
	"path/filepath"
	"strings"
)

// namedPath is one path of the config that no other may contain or lie in.
// Mount marks an entry of the vod section: two mounts may share or nest
// directories (R-V2).
type namedPath struct {
	Key, Path  string
	Dir, Mount bool
}

// pathsOf is the hook of R-V18: every path CheckPaths compares. Later
// milestones append their keys here, at the end, and nothing else.
//
// CheckPaths names the later entry of a pair first, so the order here is
// the order of the error texts: the config file, the TLS files and the
// assets directory first, then the mounts, then what is appended.
func pathsOf(doc Document, configFile string) []namedPath {
	paths := make([]namedPath, 0, 6+len(doc.VOD))
	paths = append(paths,
		namedPath{Key: "the config file", Path: configFile},
		namedPath{Key: "server.tls.cert_file", Path: doc.Server.TLS.CertFile},
		namedPath{Key: "server.tls.key_file", Path: doc.Server.TLS.KeyFile},
		namedPath{Key: "server.assets_dir", Path: doc.Server.AssetsDir, Dir: true},
	)
	for i, m := range doc.VOD {
		paths = append(paths, namedPath{Key: fmt.Sprintf("vod[%d].path", i), Path: m.Path, Dir: true, Mount: true})
	}
	if doc.Webhooks.FileRoot != "" {
		paths = append(paths, namedPath{Key: "webhooks.file_root", Path: doc.Webhooks.FileRoot, Dir: true})
	}
	if doc.DVR.Dir != "" {
		paths = append(paths, namedPath{Key: dvrDirKey, Path: doc.DVR.Dir, Dir: true})
	}
	if doc.Sessions.GeoIPDB != "" {
		paths = append(paths, namedPath{Key: GeoIPDBKey, Path: doc.Sessions.GeoIPDB})
	}
	return paths
}

// CheckPaths returns R-V18's errors for doc and the config file's path,
// keys only. The server calls it at start and in every apply.
//
// Each path of pathsOf that is not empty is made absolute against the
// working directory and cleaned, without looking at the file system (as
// R-V2: lexical, so a symlink is not followed). A pair fails when one of
// them is a directory that equals or contains the other: "vod[0].path and
// server.assets_dir: one contains the other (...)", the later entry of
// pathsOf first, followed by what to move ("move one of them" when the two
// are the same path). The comparison is of bytes: case-sensitive, also on a
// file system that is not. Two vod mounts may share or nest
// directories (R-V2), so their pairs are exempt, and two files never fail.
// No error quotes a path, since the server shows them to every viewer in
// load_errors. The list is capped as Parse's errors are.
func CheckPaths(doc Document, configFile string) []error {
	var paths []namedPath
	var errs []error
	for _, p := range pathsOf(doc, configFile) {
		if p.Path == "" {
			continue
		}
		abs, err := filepath.Abs(p.Path)
		if err != nil {
			// Only a relative path fails, when the working directory
			// cannot be read; the error's text could hold a path.
			errs = append(errs, fmt.Errorf("%s: the working directory cannot be read to resolve it", p.Key))
			continue
		}
		p.Path = abs
		paths = append(paths, p)
	}
	for j, b := range paths {
		for _, a := range paths[:j] {
			if a.Mount && b.Mount {
				continue
			}
			if contains := (a.Dir && within(b.Path, a.Path)) || (b.Dir && within(a.Path, b.Path)); !contains {
				continue
			}
			move := "move the file out of the directory"
			switch {
			case a.Path == b.Path:
				move = "move one of them"
			case a.Dir && b.Dir:
				move = "move one directory out of the other"
			}
			errs = append(errs, fmt.Errorf("%s and %s: one contains the other (%s)", b.Key, a.Key, move))
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return cappedErrors(errs)
}

// within reports whether the clean absolute path inner is outer or lies
// inside it.
func within(inner, outer string) bool {
	return inner == outer || strings.HasPrefix(inner, strings.TrimSuffix(outer, string(filepath.Separator))+string(filepath.Separator))
}
