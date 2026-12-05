package gateway

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func encodeKey(key []byte) ([]byte, error)  { return protectKey(key, true) }
func decodeKey(data []byte) ([]byte, error) { return protectKey(data, false) }

func protectKey(data []byte, encrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("empty Gateway key file")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if encrypt {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	bytes := unsafe.Slice(out.Data, out.Size)
	defer clear(bytes)
	return append([]byte(nil), bytes...), nil
}
