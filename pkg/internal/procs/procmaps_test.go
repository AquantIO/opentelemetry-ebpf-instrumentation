// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// some tests here rely on concrete values for os.GetPageSize() that might differ in non-Linux environments
//go:build linux

package procs

import (
	"debug/elf"
	"testing"

	"github.com/prometheus/procfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModulePathMatching(t *testing.T) {
	maps := makeProcFSMaps([]string{"/something/something/libssl.so.3", "anon_inode:[io_uring]"})

	assert.Nil(t, LibPath("node", maps))
	assert.Equal(t, procPSFromPath("/something/something/libssl.so.3"), LibPath("libssl.so", maps))

	maps = makeProcFSMaps([]string{"libssl.so", "/node"})

	assert.Equal(t, procPSFromPath("/node"), LibPath("node", maps))
	assert.Nil(t, LibPath("libssl.so", maps))
}

func TestVendoredLibPaths(t *testing.T) {
	const (
		systemSSL     = "/usr/lib/x86_64-linux-gnu/libssl.so.3"
		psycopg2SSL   = "/app/site-packages/psycopg2_binary.libs/libssl-ce04ce0e.so.1.1"
		psycopgSSL    = "/app/site-packages/psycopg_binary.libs/libssl-a3315354.so.3"
		psycopgCrypto = "/app/site-packages/psycopg_binary.libs/libcrypto-81ffa89e.so.3"
	)
	maps := makeProcFSMaps([]string{
		systemSSL,
		psycopg2SSL,
		psycopgSSL,
		psycopgCrypto,
		"/usr/lib64/libssl3.so",
		"/app/site-packages/foo.libs/libssl-notahash.so.3",
		"/app/site-packages/foo.libs/libssl-ce04ce0e.so3",
	})
	maps = append(maps, &procfs.ProcMap{
		Pathname: "/app/site-packages/foo.libs/libssl-0123abcd.so.3",
		Perms:    &procfs.ProcMapPermissions{Read: true},
	})

	assert.Equal(t, []*procfs.ProcMap{procPSFromPath(psycopg2SSL), procPSFromPath(psycopgSSL)},
		VendoredLibPaths("libssl.so", maps))
	assert.Equal(t, []*procfs.ProcMap{procPSFromPath(psycopgCrypto)}, VendoredLibPaths("libcrypto.so", maps))

	assert.Empty(t, VendoredLibPaths("libuv.so", maps))
	assert.Empty(t, VendoredLibPaths("node", maps))
	assert.Empty(t, VendoredLibPaths("libpython3.", maps))
	assert.Empty(t, VendoredLibPaths("libSystem.Security.Cryptography.Native.OpenSsl.so", maps))
}

func makeProcFSMaps(paths []string) []*procfs.ProcMap {
	res := []*procfs.ProcMap{}

	for _, path := range paths {
		p := procfs.ProcMap{Pathname: path, Perms: &procfs.ProcMapPermissions{Execute: true}}
		res = append(res, &p)
	}

	return res
}

func procPSFromPath(path string) *procfs.ProcMap {
	return &procfs.ProcMap{Pathname: path, Perms: &procfs.ProcMapPermissions{Execute: true}}
}

func TestExeLoadBias(t *testing.T) {
	maps := []*procfs.ProcMap{{
		StartAddr: 0x7f0000400000,
		Offset:    0,
		Pathname:  "/proc/123/exe",
	}}
	progs := []*elf.Prog{{
		ProgHeader: elf.ProgHeader{
			Type:  elf.PT_LOAD,
			Off:   0,
			Vaddr: 0x400000,
		},
	}}

	bias, err := exeLoadBias("/proc/123/exe", maps, progs)
	require.NoError(t, err)
	assert.Equal(t, uint64(0x7f0000000000), bias)
}

func TestExeLoadBiasETExec(t *testing.T) {
	maps := []*procfs.ProcMap{{
		StartAddr: 0x400000,
		Offset:    0,
		Pathname:  "/proc/123/exe",
	}}
	progs := []*elf.Prog{{
		ProgHeader: elf.ProgHeader{
			Type:  elf.PT_LOAD,
			Off:   0,
			Vaddr: 0x400000,
		},
	}}

	bias, err := exeLoadBias("/proc/123/exe", maps, progs)
	require.NoError(t, err)
	assert.Equal(t, uint64(0), bias)
}

func TestExeLoadBiasMatchesMappingOffset(t *testing.T) {
	maps := []*procfs.ProcMap{{
		StartAddr: 0x7f0000401000,
		Offset:    0x1000,
		Pathname:  "/proc/123/exe",
	}}
	progs := []*elf.Prog{{
		ProgHeader: elf.ProgHeader{
			Type:  elf.PT_LOAD,
			Off:   0x1000,
			Vaddr: 0x401000,
		},
	}}

	bias, err := exeLoadBias("/proc/123/exe", maps, progs)
	require.NoError(t, err)
	assert.Equal(t, uint64(0x7f0000000000), bias)
}

func TestFindMappingLoadBias(t *testing.T) {
	maps := []*procfs.ProcMap{{
		StartAddr: 0x7f0000401000,
		Offset:    0x1000,
		Dev:       42,
		Inode:     99,
	}}
	progs := []*elf.Prog{{ProgHeader: elf.ProgHeader{
		Type: elf.PT_LOAD, Off: 0x1000, Vaddr: 0x401000,
	}}}

	bias, err := FindMappingLoadBias(maps, progs, 42, 99)
	require.NoError(t, err)
	assert.Equal(t, uint64(0x7f0000000000), bias)
}
