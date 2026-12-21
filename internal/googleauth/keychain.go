package googleauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Existing private-file sessions keep their backend through logout. The next
// sign-in uses Keychain unless the profile owner disabled it.
func sessionInKeychain(path string) bool {
	disabled := os.Getenv("GX_DISABLE_KEYCHAIN")
	if runtime.GOOS != "darwin" || disabled == "1" || strings.EqualFold(disabled, "true") {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func sessionService(path string) string {
	return fmt.Sprintf("gx.google-session.%x", sha256.Sum256([]byte(path)))
}

func keychainPresence(ctx context.Context, path string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", sessionService(path), "-a", "gx").Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 44 {
		return false, nil
	}
	return err == nil, err
}

const sessionScript = `ObjC.import("Foundation");
ObjC.import("Security");
function run(args) {
    const ref = value => ObjC.castRefToObject(value);
    const q = $.NSMutableDictionary.alloc.init;
    q.setObjectForKey(ref($.kSecClassGenericPassword), ref($.kSecClass));
    q.setObjectForKey($(args[1]), ref($.kSecAttrService));
    q.setObjectForKey($("gx"), ref($.kSecAttrAccount));
    let status;
    if (args[0] === "read") {
        q.setObjectForKey($.NSNumber.numberWithBool(true), ref($.kSecReturnData));
        const result = Ref();
        status = $.SecItemCopyMatching(q, result);
        if (status === -25300) return;
        if (status === 0) $.NSFileHandle.fileHandleWithStandardOutput.writeData(ref(result[0]));
    } else if (args[0] === "write") {
        const data = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile;
        const changes = $.NSMutableDictionary.alloc.init;
        changes.setObjectForKey(data, ref($.kSecValueData));
        status = $.SecItemUpdate(q, changes);
        if (status === -25300) {
            q.setObjectForKey(data, ref($.kSecValueData));
            status = $.SecItemAdd(q, null);
        }
    } else {
        status = $.SecItemDelete(q);
        if (status === -25300) return;
    }
    if (status !== 0) throw new Error("Keychain operation failed");
}`

func keychainRecord(ctx context.Context, path, op string, data []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-l", "JavaScript", "-e", sessionScript, op, sessionService(path))
	cmd.Stdin = bytes.NewReader(data)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	result, readErr := io.ReadAll(io.LimitReader(stdout, recordLimit+1))
	stdout.Close()
	waitErr := cmd.Wait()
	if readErr != nil || waitErr != nil || len(result) > recordLimit {
		clear(result)
		return nil, errors.Join(readErr, waitErr, errors.New("could not "+op+" Google session in macOS Keychain"))
	}
	if op == "read" && len(result) == 0 {
		return nil, os.ErrNotExist
	}
	return result, nil
}

func writeKeychainRecord(ctx context.Context, path string, data []byte) error {
	if _, err := keychainRecord(ctx, path, "write", data); err != nil {
		return err
	}
	saved, err := keychainRecord(ctx, path, "read", nil)
	defer clear(saved)
	if err != nil {
		return err
	}
	if !bytes.Equal(saved, data) {
		return errors.New("saved Google Keychain session did not match the submitted session")
	}
	return nil
}
