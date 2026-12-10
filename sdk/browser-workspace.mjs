// A snapshot filesystem for Go's js/wasm host ABI. Paths are absolute POSIX
// names. Only the supplied files and their parent directories exist.
export function createWorkspaceFS(files = {}) {
  const entries = new Map();
  const handles = new Map();
  const encoder = new TextEncoder();
  const decoder = new TextDecoder();
  const timestamp = Date.now();
  let nextFD = 3;
  function entry(path, bytes) {
    const directory = bytes === undefined;
    entries.set(path, {bytes, children: new Set(), stat: {
      dev: 1, ino: entries.size + 1, mode: directory ? 0o40555 : 0o100444, nlink: 1,
      uid: 0, gid: 0, rdev: 0, size: bytes?.length ?? 0, blksize: 4096,
      blocks: Math.ceil((bytes?.length ?? 0) / 512), atimeMs: timestamp, mtimeMs: timestamp, ctimeMs: timestamp,
      isDirectory: () => directory,
    }});
  }
  entry('/');
  for (const [name, value] of Object.entries(files)) {
    const parts = name.split('/').slice(1);
    if (!name.startsWith('/') || name.includes('\0') || parts.some(p => !p || p === '.' || p === '..')) {
      throw new TypeError('workspace entries need canonical absolute paths');
    }
    if (value !== null && typeof value !== 'string' && !(value instanceof Uint8Array)) {
      throw new TypeError('workspace entries must be strings, bytes or null for directories');
    }
    let parent = '/';
    for (const [i, part] of parts.entries()) {
      const path = parent === '/' ? '/' + part : parent + '/' + part;
      const directory = i < parts.length - 1 || value === null;
      if (entries.has(path)) {
        if (!directory || !entries.get(path).stat.isDirectory()) throw new TypeError('conflicting workspace path: ' + path);
      } else {
        entry(path, directory ? undefined : typeof value === 'string' ? encoder.encode(value) : Uint8Array.from(value));
        entries.get(parent).children.add(part);
      }
      parent = path;
    }
  }
  const error = code => Object.assign(new Error(code), {code});
  const lookup = path => entries.get(path.replace(/\/+$/, '') || '/');
  function stat(path, cb) {
    const file = lookup(path);
    file ? cb(null, file.stat) : cb(error('ENOENT'));
  }
  function writeSync(fd, bytes) {
    if (fd !== 1 && fd !== 2) throw error('EROFS');
    (fd === 2 ? console.error : console.log)(decoder.decode(bytes));
    return bytes.length;
  }
  const fs = {
    constants: {O_WRONLY:1, O_RDWR:2, O_CREAT:64, O_EXCL:128, O_TRUNC:512, O_APPEND:1024, O_DIRECTORY:65536},
    stat, lstat:stat, writeSync,
    open(path, flags, mode, cb) {
      if (flags & (1 | 2 | 64 | 512 | 1024)) return cb(error('EROFS'));
      const file = lookup(path);
      if (!file) return cb(error('ENOENT'));
      if ((flags & 65536) && !file.stat.isDirectory()) return cb(error('ENOTDIR'));
      const fd = nextFD++;
      handles.set(fd, {file, position:0});
      cb(null, fd);
    },
    fstat(fd, cb) {
      const handle = handles.get(fd);
      handle ? cb(null, handle.file.stat) : cb(error('EBADF'));
    },
    close(fd, cb) { cb(handles.delete(fd) ? null : error('EBADF')); },
    readdir(path, cb) {
      const file = lookup(path);
      if (!file) return cb(error('ENOENT'));
      if (!file.stat.isDirectory()) return cb(error('ENOTDIR'));
      cb(null, [...file.children]);
    },
    read(fd, buffer, offset, length, position, cb) {
      const handle = handles.get(fd);
      if (!handle) return cb(error('EBADF'));
      if (!handle.file.bytes) return cb(error('EISDIR'));
      const start = position ?? handle.position;
      const chunk = handle.file.bytes.subarray(start, start + length);
      buffer.set(chunk, offset);
      if (position == null) handle.position += chunk.length;
      cb(null, chunk.length);
    },
    readlink(path, cb) { cb(error(lookup(path) ? 'EINVAL' : 'ENOENT')); },
    write(fd, buffer, offset, length, position, cb) {
      if (fd !== 1 && fd !== 2) return cb(error('EROFS'));
      cb(null, writeSync(fd, buffer.subarray(offset, offset + length)));
    },
  };
  for (const op of ['chmod','chown','fchmod','fchown','fsync','ftruncate','lchown','link','mkdir',
    'rename','rmdir','symlink','truncate','unlink','utimes']) {
    fs[op] = (...args) => args.at(-1)(error('EROFS'));
  }
  return fs;
}
