//go:build !unix

package bitcask

import "os"

func lockFile(*os.File) error {
	return ErrUnsupportedPlatform
}

func unlockFile(*os.File) error {
	return nil
}
