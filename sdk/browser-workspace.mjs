// A snapshot filesystem for Go's js/wasm host ABI. Paths are absolute POSIX
// names. Only the supplied files and their parent directories exist.
export function createWorkspaceFS(files = {}, {writable = false} = {}) {
  const entries = new Map();
  const handles = new Map();
  const encoder = new TextEncoder();
  const decoder = new TextDecoder();
  let nextInode = 1;
  let nextFD = 3;
  function entry(path, bytes, mode) {
    const timestamp = Date.now();
    const directory = bytes === undefined;
    // Snapshots carry bytes without modes. Restore writable entries as owner-only,
    // including private profile journals that gx reopens on the next launch.
    const directoryMode = writable ? 0o700 : 0o555;
    const fileMode = writable ? 0o600 : 0o444;
    const permissions = mode ?? (directory ? directoryMode : fileMode);
    entries.set(path, {bytes, children: new Set(), stat: {
      dev: 1, ino: nextInode++, mode: (directory ? 0o40000 : 0o100000) | permissions, nlink: 1,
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
  const parentOf = path => path.slice(0, path.lastIndexOf('/')) || '/';
  const nameOf = path => path.slice(path.lastIndexOf('/') + 1);
  function parentError(path) {
    const dir = entries.get(parentOf(path));
    if (!dir) return error('ENOENT');
    if (!dir.stat.isDirectory()) return error('ENOTDIR');
  }
  function updateSize(file, length) {
    if (!Number.isSafeInteger(length) || length < 0) throw error('EINVAL');
    if (length !== file.bytes.length) {
      const bytes = new Uint8Array(length);
      bytes.set(file.bytes.subarray(0, length));
      file.bytes = bytes;
    }
    file.stat.size = length;
    file.stat.blocks = Math.ceil(length / 512);
    file.stat.mtimeMs = file.stat.ctimeMs = Date.now();
  }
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
      const writing = Boolean(flags & 3);
      if (!writable && (flags & (1 | 2 | 64 | 512 | 1024))) return cb(error('EROFS'));
      let file = lookup(path);
      if (!file) {
        if (!(flags & 64) || flags & 65536) return cb(error('ENOENT'));
        const problem = parentError(path);
        if (problem) return cb(problem);
        entry(path, new Uint8Array(), mode);
        entries.get(parentOf(path)).children.add(nameOf(path));
        file = entries.get(path);
      } else if ((flags & 64) && (flags & 128)) return cb(error('EEXIST'));
      if ((flags & 65536) && !file.stat.isDirectory()) return cb(error('ENOTDIR'));
      if (writing && file.stat.isDirectory()) return cb(error('EISDIR'));
      if (writing && (flags & 512)) updateSize(file, 0);
      const fd = nextFD++;
      handles.set(fd, {file, position:0, flags});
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
      if (handle.flags & 1) return cb(error('EBADF'));
      if (!handle.file.bytes) return cb(error('EISDIR'));
      const start = position ?? handle.position;
      const chunk = handle.file.bytes.subarray(start, start + length);
      buffer.set(chunk, offset);
      if (position == null) handle.position += chunk.length;
      cb(null, chunk.length);
    },
    readlink(path, cb) { cb(error(lookup(path) ? 'EINVAL' : 'ENOENT')); },
    write(fd, buffer, offset, length, position, cb) {
      if (fd === 1 || fd === 2) return cb(null, writeSync(fd, buffer.subarray(offset, offset + length)));
      if (!writable) return cb(error('EROFS'));
      const h = handles.get(fd);
      if (!h || !(h.flags & 3)) return cb(error('EBADF'));
      const start = h.flags & 1024 ? h.file.bytes.length : position ?? h.position;
      updateSize(h.file, Math.max(h.file.bytes.length, start + length));
      h.file.bytes.set(buffer.subarray(offset, offset + length), start);
      if (position == null) h.position = start + length;
      cb(null, length);
    },
    snapshot() {
      return Object.fromEntries([...entries].filter(([path]) => path !== '/').map(([path, file]) =>
        [path, file.bytes?.slice() ?? null]));
    },
  };
  for (const op of ['chmod','chown','fchmod','fchown','fsync','ftruncate','lchown','link','mkdir',
    'rename','rmdir','symlink','truncate','unlink','utimes']) {
    fs[op] = (...args) => args.at(-1)(error(writable ? 'ENOSYS' : 'EROFS'));
  }
  if (!writable) return fs;

  function detach(path) {
    const file = entries.get(path);
    entries.delete(path);
    entries.get(parentOf(path)).children.delete(nameOf(path));
    file.stat.nlink--;
  }
  function remove(path, directory, cb) {
    const file = entries.get(path);
    if (!file) return cb(error('ENOENT'));
    if (path === '/') return cb(error('EBUSY'));
    if (directory !== file.stat.isDirectory()) return cb(error(directory ? 'ENOTDIR' : 'EISDIR'));
    if (file.children.size) return cb(error('ENOTEMPTY'));
    detach(path);
    cb(null);
  }
  Object.assign(fs, {
    mkdir(path, mode, cb) {
      if (entries.has(path)) return cb(error('EEXIST'));
      const problem = parentError(path);
      if (problem) return cb(problem);
      entry(path, undefined, mode);
      entries.get(parentOf(path)).children.add(nameOf(path));
      cb(null);
    },
    unlink(path, cb) { remove(path, false, cb); },
    rmdir(path, cb) { remove(path, true, cb); },
    link(source, dest, cb) {
      const file = entries.get(source);
      if (!file) return cb(error('ENOENT'));
      if (file.stat.isDirectory()) return cb(error('EPERM'));
      if (entries.has(dest)) return cb(error('EEXIST'));
      const problem = parentError(dest);
      if (problem) return cb(problem);
      entries.set(dest, file);
      entries.get(parentOf(dest)).children.add(nameOf(dest));
      file.stat.nlink++;
      cb(null);
    },
    rename(source, dest, cb) {
      const file = entries.get(source);
      if (!file) return cb(error('ENOENT'));
      if (source === '/' || dest === '/') return cb(error('EBUSY'));
      const replaced = entries.get(dest);
      if (replaced === file) return cb(null);
      if (dest.startsWith(source + '/')) return cb(error('EINVAL'));
      const problem = parentError(dest);
      if (problem) return cb(problem);
      if (replaced) {
        if (replaced.stat.isDirectory() !== file.stat.isDirectory()) return cb(error(file.stat.isDirectory() ? 'ENOTDIR' : 'EISDIR'));
        if (replaced.children.size) return cb(error('ENOTEMPTY'));
        detach(dest);
      }
      for (const [path, node] of [...entries]) {
        if (path === source || path.startsWith(source + '/')) {
          entries.delete(path);
          entries.set(dest + path.slice(source.length), node);
        }
      }
      entries.get(parentOf(source)).children.delete(nameOf(source));
      entries.get(parentOf(dest)).children.add(nameOf(dest));
      cb(null);
    },
    chmod(path, mode, cb) {
      const file = entries.get(path);
      if (!file) return cb(error('ENOENT'));
      file.stat.mode = (file.stat.mode & ~0o7777) | (mode & 0o7777);
      cb(null);
    },
    fchmod(fd, mode, cb) {
      const file = handles.get(fd)?.file;
      if (!file) return cb(error('EBADF'));
      file.stat.mode = (file.stat.mode & ~0o7777) | (mode & 0o7777);
      cb(null);
    },
    fsync(fd, cb) { cb(handles.has(fd) ? null : error('EBADF')); },
    // The descriptor owns its lock until close, including across Go instances
    // which share this filesystem in the same browser worker.
    gxTryLock(fd, shared) {
      const handle = handles.get(fd);
      if (!handle) return false;
      for (const h of handles.values()) {
        if (h !== handle && h.file === handle.file && h.lock && !(shared && h.lock === 'shared')) return false;
      }
      handle.lock = shared ? 'shared' : 'exclusive';
      return true;
    },
  });
  return fs;
}
