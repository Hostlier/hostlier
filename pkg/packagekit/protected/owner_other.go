//go:build windows

package protected

import "os"

func ownedByTrustedUser(_ os.FileInfo) bool { return true }
