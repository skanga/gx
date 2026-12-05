//go:build !windows

package gateway

func encodeKey(key []byte) ([]byte, error)  { return key, nil }
func decodeKey(data []byte) ([]byte, error) { return data, nil }
