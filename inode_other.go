//go:build !unix

package main

import "os"

// fileInode returns 0 on systems without inodes
func fileInode(info os.FileInfo) uint64 {
	return 0
}
