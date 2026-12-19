package mcp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"gx/internal/filelock"
)

// Use a short local socket path independent of the workspace. Only the
// current user may attach: the owner accepts process launches and their env.
func ownerPath(storage string) (string, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return "", err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sid := user.User.Sid
	dir := filepath.Join(base, "gx-mcp")
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return "", err
	}
	sd, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err = windows.CreateDirectory(name, &sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return "", err
	}
	attrs, err := windows.GetFileAttributes(name)
	if err != nil || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return "", os.ErrPermission
	}
	actual, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return "", err
	}
	owner, _, err := actual.Owner()
	if err != nil || owner == nil || !owner.Equals(sid) {
		return "", os.ErrPermission
	}
	acl, _, err := actual.DACL()
	if err != nil || acl == nil || acl.AceCount != 1 {
		return "", os.ErrPermission
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if windows.GetAce(acl, 0, &ace) != nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || !(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(sid) {
		return "", os.ErrPermission
	}
	abs, err := filepath.Abs(storage)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(abs))
	path := filepath.Join(dir, fmt.Sprintf("%x.sock", hash[:16]))
	if len(path) >= 108 {
		return "", errors.New("MCP socket path too long")
	}
	return path, nil
}

// Windows cannot inherit a Go Unix listener through exec.ExtraFiles. The
// child binds it under the owner lock. Competing starters exit immediately.
func openShared(parent context.Context, storage, cwd string, s *Server) (*connection, error) {
	path, err := ownerPath(storage)
	if err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(parent, startupTimeout(s))
	defer cancel()
	var exited chan struct{}
	for {
		var dial net.Dialer
		peer, err := dial.DialContext(ctx, "unix", path)
		if err == nil {
			return sharedConnection(peer, attachment{Launch: stdioLaunch(cwd, s), Name: s.Name, Source: s.Source, Workspace: cwd, Startup: startupTimeout(s)}), nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if exited == nil {
			exe, err := os.Executable()
			if err != nil {
				return nil, nil
			}
			cmd := exec.Command(exe, "--gx-internal-mcp-owner", storage)
			cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
			if cmd.Start() != nil {
				return nil, nil
			}
			exited = make(chan struct{})
			go func() { _ = cmd.Wait(); close(exited) }()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			// Another owner may still be starting. Fall back to private stdio
			// when Windows or the filesystem lacks AF_UNIX support.
			held, err := filelock.Held(path + ".lock")
			if err != nil || !held {
				return nil, nil
			}
		default:
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func ServeOwner(storage string) error {
	path, err := ownerPath(storage)
	if err != nil {
		return err
	}
	lock, err := filelock.Try(path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	socket, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer socket.Close()
	return serveOwnerSocket(socket)
}
