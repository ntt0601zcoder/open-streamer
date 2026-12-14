// Package vod is the VOD library: named mounts of host directories (the
// config's vod section), the one rule a path in a VOD follows, and the file
// operations of the VOD API. It uses the standard library only.
//
// A mount's name matches ^[a-z][a-z0-9-]{0,31}$ and is no input scheme
// (Reserved); its directory is absolute, clean, and on Unix neither is,
// contains nor lies in a system directory (a guard against a typo, not a
// boundary: only an editor writes the config). New never looks at the file
// system: a missing directory is a mount that is not available.
//
// A path in a VOD (R-V4) is written from the mount's root with '/' and taken
// literally: no percent-decoding, no host. CheckPath refuses an empty path,
// a leading '/', an empty segment, a segment that starts with '.' (".",
// "..", hidden files and the upload temp files), the bytes \ % ? # @ = (and
// ':' on Windows), control and invisible formatting characters (Unicode Cc,
// Zl, Zp and the bidirectional controls), invalid UTF-8, more than 1024
// bytes, a segment over 255 bytes, more than 32 segments, and any extension
// but .mp4, .m4v, .mov and .ts (ASCII case ignored), which picks the
// container. Each refusal is a PathError with a fixed reason that never
// quotes the path. CheckDir is the same rule for a directory, without the
// extension.
//
// Every open, stat, list, mkdir, rename and remove goes through os.OpenRoot
// over the mount's directory (R-V5), which refuses ".." and any symlink that
// resolves outside it (or is absolute) and follows one that stays inside;
// the mount's own directory may be a symlink. Only regular files are VOD
// files: on Unix an open adds O_NONBLOCK, so a FIFO never blocks it, and a
// file that is no regular one is ErrNotRegular. The root's errors are mapped
// by a whitelist: a permission error stays fs.ErrPermission; on Unix EMFILE,
// ENFILE, EIO and ENOMEM are ErrIO, whose cause Cause returns for the
// operator's log; everything else (an escape, ELOOP, ENOTDIR, ENAMETOOLONG,
// a dangling link) is fs.ErrNotExist. No error of this package is an
// *fs.PathError or holds a host path.
//
// An upload (R-V13) is judged before a byte of its body is read: a target
// that is a directory, or a parent that is a file, is a ConflictError, and
// the If-Match and If-None-Match conditions are applied to the file as it
// stands. Its first 512 bytes must be of its type (a .ts starts with 0x47,
// and holds it at 188 when it has 376 bytes; the MP4 family starts with an
// ftyp, styp, moov, mdat, free, skip, wide or pnot box), and it holds at
// most MaxFileBytes. Missing parents are made (0755); the bytes go to a temp
// file .<name>.<8 hex digits>.vodtmp (0644, O_EXCL) in the target's
// directory, which is fsynced, renamed over the target, and the directory
// fsynced, so a reader sees the old bytes or the new ones whole. The
// conditions are judged again under the library's mutex right before the
// rename. A failed upload removes its temp file and the directories it made,
// innermost first, each only while empty; each upload removes, in its
// target's directory, the temp files whose modification time is more than
// 24 hours old (a running upload keeps its own fresh). A delete removes one
// regular file, or a link itself and never its target, never a directory,
// under the same mutex.
//
// An ETag (R-V14) is the first 32 hex digits of SHA-256 over the file's
// device, inode, size and modification time in nanoseconds on Unix (its size
// and modification time elsewhere), quoted. A rename gives a new inode, so a
// replacement always changes it; a hand edit in place at the same size
// within one tick of the file system's clock does not, which is outside the
// contract.
package vod
