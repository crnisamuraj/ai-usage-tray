//go:build ignore

package main

import (
	"debug/elf"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintf(os.Stderr, "usage: addupdinfo <elf-path> <update-info>\n")
		os.Exit(2)
	}
	elfPath := os.Args[1]
	info := os.Args[2]

	ef, err := elf.Open(elfPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open ELF %s: %v\n", elfPath, err)
		os.Exit(1)
	}
	sec := ef.Section(".upd_info")
	if sec == nil {
		_ = ef.Close()
		fmt.Fprintf(os.Stderr, "ELF %s missing .upd_info section\n", elfPath)
		os.Exit(1)
	}
	offset := int64(sec.Offset)
	secSize := int(sec.Size)
	_ = ef.Close()

	if len(info) >= secSize {
		fmt.Fprintf(os.Stderr, "update info (%d bytes) exceeds .upd_info capacity (%d bytes)\n", len(info), secSize-1)
		os.Exit(1)
	}

	buf := make([]byte, secSize)
	copy(buf, info)

	f, err := os.OpenFile(elfPath, os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open %s read-write: %v\n", elfPath, err)
		os.Exit(1)
	}
	if _, err := f.WriteAt(buf, offset); err != nil {
		_ = f.Close()
		fmt.Fprintf(os.Stderr, "write .upd_info at offset %d: %v\n", offset, err)
		os.Exit(1)
	}
	if err := f.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "close %s: %v\n", elfPath, err)
		os.Exit(1)
	}
	fmt.Printf("embedded .upd_info (%d bytes at offset 0x%x) into %s\n", len(info), offset, elfPath)
}
