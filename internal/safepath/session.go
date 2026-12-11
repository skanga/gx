package safepath

import (
	"errors"
	"os"
)

// OpenSessionFile reopens a retired credential record and refuses additional
// links to a live record. The caller reads from the checked handle.
func OpenSessionFile(path string) (*os.File, error) {
	return openSessionFile(path, Open)
}

func openSessionFile(path string, open func(string, bool) (*os.File, error)) (*os.File, error) {
	for range 3 {
		f, err := open(path, false)
		if err != nil {
			return nil, err
		}
		links, err := linkCount(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if links == 1 {
			return f, nil
		}
		f.Close()
		if links > 1 {
			return nil, errors.New("credential record has multiple hard links")
		}
	}
	return nil, errors.New("credential record kept changing while opening it")
}
