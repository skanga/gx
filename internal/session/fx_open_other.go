//go:build !unix

package session

import "os"

const fxResumeFlags = os.O_RDWR
