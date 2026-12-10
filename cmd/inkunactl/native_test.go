package main

import (
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// thinMachO is the header of a 64-bit Mach-O executable for cpu, with no
// load commands: enough for debug/macho to read.
func thinMachO(cpu macho.Cpu) []byte {
	header := make([]byte, 32)
	binary.LittleEndian.PutUint32(header[0:], macho.Magic64)
	binary.LittleEndian.PutUint32(header[4:], uint32(cpu))
	binary.LittleEndian.PutUint32(header[12:], uint32(macho.TypeExec))
	return header
}

// fatMachO is a universal binary holding one thin file for each cpu, each
// at its own 4096-byte boundary, as lipo lays them out.
func fatMachO(cpus ...macho.Cpu) []byte {
	const align = 12
	file := make([]byte, (len(cpus)+1)<<align)
	binary.BigEndian.PutUint32(file[0:], macho.MagicFat)
	binary.BigEndian.PutUint32(file[4:], uint32(len(cpus)))
	for index, cpu := range cpus {
		offset := (index + 1) << align
		thin := thinMachO(cpu)
		copy(file[offset:], thin)
		entry := file[8+20*index:]
		binary.BigEndian.PutUint32(entry[0:], uint32(cpu))
		binary.BigEndian.PutUint32(entry[8:], uint32(offset))
		binary.BigEndian.PutUint32(entry[12:], uint32(len(thin)))
		binary.BigEndian.PutUint32(entry[16:], align)
	}
	return file
}

func TestOnlyAUniversalBuildWithArm64RestartsNatively(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content []byte
		want    bool
	}{
		{"universal", fatMachO(macho.CpuAmd64, macho.CpuArm64), true},
		// go run with an Intel Go builds this: there is nothing to restart as.
		{"Intel only", thinMachO(macho.CpuAmd64), false},
		{"universal without arm64", fatMachO(macho.CpuAmd64, macho.Cpu386), false},
		{"not Mach-O", []byte("#!/bin/sh\n"), false},
	}
	dir := t.TempDir()
	for _, test := range cases {
		path := filepath.Join(dir, test.name)
		if err := os.WriteFile(path, test.content, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := hasArm64(path); got != test.want {
			t.Errorf("%s: hasArm64 = %v, want %v", test.name, got, test.want)
		}
	}
	if hasArm64(filepath.Join(dir, "missing")) {
		t.Error("a missing file has arm64")
	}
}
