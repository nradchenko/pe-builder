// Copyright 2026 Nikita Radchenko
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"encoding/binary"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nradchenko/pe-builder/inf"
	"github.com/nradchenko/pe-builder/internal/buildinfo"
	"github.com/nradchenko/pe-builder/source"
)

func TestBuiltinPoweroff(t *testing.T) {
	// poweroff is a built-in, build-capable plugin.
	names, err := Builtin().List()
	if err != nil {
		t.Fatal(err)
	}
	if !containsStr(names, "poweroff") {
		t.Fatalf("built-in plugins = %v, want poweroff among them", names)
	}
	fsys, canonical, ok := Builtin().Resolve("poweroff")
	if !ok {
		t.Fatal("Resolve(poweroff) not found in the built-in source")
	}
	p, err := ParseFS(fsys, canonical, Target{Build: 2600})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Build.Present {
		t.Fatal("poweroff has no [Build] section")
	}
	if !containsStr(p.Build.Requires, "make") || !containsStr(p.Build.Produces, "poweroff.exe") {
		t.Errorf("poweroff [Build] = %+v, want make in Requires and poweroff.exe Produces", p.Build)
	}

	// It ships source, not a binary.
	if _, err := fs.Stat(fsys, "poweroff.exe"); err == nil {
		t.Error("the built-in poweroff embeds a prebuilt poweroff.exe; it must ship source only")
	}
	if _, err := fs.Stat(fsys, "poweroff.c"); err != nil {
		t.Errorf("poweroff.c not embedded: %v", err)
	}

	// Build it for real when the host can. Two gates, because they fail differently:
	//
	// make is looked up by name, which is legitimate precisely because that name is invariant
	// — it is the one thing [Build] Requires still names. Without it RunBuild refuses before
	// the recipe runs, so the recipe's own verdict never appears.
	//
	// The compiler is not looked up: which name a MinGW-w64 toolchain installs varies, and
	// gating on the Debian one turns a native toolchain into a silent skip, so the compile
	// would never run on the platform that resolution exists for. Attempt the build and skip
	// only on the recipe's own "no toolchain" verdict.
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not present; skipping the compile")
	}
	d := &Discovered{Name: canonical, Source: BuiltinLabel, FS: fsys, Units: []*Plugin{p}}
	built, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
	if err != nil {
		if strings.Contains(err.Error(), "no MinGW-w64 toolchain") {
			t.Skip("no MinGW-w64 toolchain on PATH; skipping the compile")
		}
		t.Fatalf("poweroff build failed: %v", err)
	}
	if !built.Produces["poweroff.exe"] {
		t.Fatal("build did not produce poweroff.exe")
	}
	bin, err := fs.ReadFile(built.Dir, "poweroff.exe")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(bin, []byte("MZ")) {
		t.Error("produced poweroff.exe is not a PE/DOS executable (no MZ header)")
	}
}

// toolchainLiteral reports why a [Build] Requires entry is a toolchain program name, or "" if
// it is not one. Both halves matter, and neither covers the other: a triple-prefixed name is
// absent on a native toolchain, while a plain one is absent on a cross-only host (a CI image
// carrying i686-w64-mingw32-gcc and no host gcc) — and names the wrong compiler where it does
// exist. Either way RunBuild's LookPath refuses a build the recipe would have completed.
func toolchainLiteral(tool string) string {
	if strings.Contains(tool, "-w64-mingw32") {
		return "a toolchain-specific program name"
	}
	switch tool {
	case "gcc", "cc", "g++", "c++", "clang", "ld", "ar", "as", "nm", "objdump", "windres", "strip":
		return "a toolchain program under its plain name"
	}
	return ""
}

// TestBuiltinRequiresNoToolchainLiteral holds every built-in to the rule, not just the one
// poweroff demonstrates: a [Build] Requires entry may name only a program whose name is the
// same on every toolchain.
//
// RunBuild LookPaths each entry before make runs, so a triple-prefixed name there refuses a
// build that would have succeeded — a native MinGW-w64 toolchain installs its programs under
// plain names, and its compiler may carry no prefixed alias at all. The Makefile resolves the
// toolchain itself (plugins/.shared/common.mk) and reports a miss, which is why the literal is
// not needed here. Matching on the triple is what the rule is about: it is precisely the part
// of a name that varies.
func TestBuiltinRequiresNoToolchainLiteral(t *testing.T) {
	names, err := Builtin().List()
	if err != nil {
		t.Fatal(err)
	}
	var checked int
	for _, name := range names {
		fsys, canonical, ok := Builtin().Resolve(name)
		if !ok {
			t.Errorf("Resolve(%s) not found in the built-in source", name)
			continue
		}
		for _, arch := range []string{"i386", "amd64"} {
			p, err := ParseFS(fsys, canonical, Target{Build: 2600, Arch: arch})
			if err != nil {
				t.Errorf("ParseFS(%s, %s): %v", name, arch, err)
				continue
			}
			if !p.Build.Present {
				continue
			}
			checked++
			for _, tool := range p.Build.Requires {
				if why := toolchainLiteral(tool); why != "" {
					t.Errorf("plugin %s [Build] for %s: Requires names %q, %s; it must name only "+
						"programs called the same everywhere (the Makefile finds the toolchain)",
						name, arch, tool, why)
				}
			}
		}
	}
	// A rule nothing is measured against is not enforced: all six build-capable plugins, both
	// architectures.
	if want := 12; checked != want {
		t.Errorf("checked %d build-capable [Build] sections, want %d — has a plugin gained or "+
			"lost a [Build], or stopped parsing?", checked, want)
	}
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

func TestParseBuildSection(t *testing.T) {
	src := `[Version]
Signature="$Windows NT$"
[PEBuilder]
Name="X"
[Build]
Requires = gcc make
Produces = tool.exe, extra.dll
Command  = make all
`
	f, err := inf.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse("x", f, Target{})
	if err != nil {
		t.Fatal(err)
	}
	b := p.Build
	if !b.Present {
		t.Fatal("Build.Present = false, want true")
	}
	if strings.Join(b.Requires, ",") != "gcc,make" {
		t.Errorf("Requires = %v, want [gcc make]", b.Requires)
	}
	if strings.Join(b.Produces, ",") != "tool.exe,extra.dll" {
		t.Errorf("Produces = %v, want [tool.exe extra.dll]", b.Produces)
	}
	if b.Command != "make all" {
		t.Errorf("Command = %q, want %q", b.Command, "make all")
	}
}

// TestParseBuildArch covers the architecture fold: [Build.<arch>] adds to [Build]
// for the matching architecture, so the shared Produces stays in [Build] while each
// architecture names its own toolchain in Requires and hands the arch to the build
// through Command. It is the compose rule the action sections use, on [Build].
func TestParseBuildArch(t *testing.T) {
	const src = `[Version]
Signature="$Windows NT$"
[PEBuilder]
Name="X"
[Build]
Produces = drv.sys
[Build.i386]
Requires = i686-w64-mingw32-gcc make
Command  = make ARCH=i386
[Build.amd64]
Requires = x86_64-w64-mingw32-gcc make
Command  = make ARCH=amd64
`
	f, err := inf.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		arch, wantReq, wantCmd string
	}{
		// The arch section's toolchain and Command apply; the shared Produces is seen
		// on every architecture.
		{"i386", "i686-w64-mingw32-gcc,make", "make ARCH=i386"},
		{"amd64", "x86_64-w64-mingw32-gcc,make", "make ARCH=amd64"},
		// An unset architecture resolves to i386, matching how folders and action
		// sections resolve it — a plugin never compiles with neither arch's toolchain.
		{"", "i686-w64-mingw32-gcc,make", "make ARCH=i386"},
	} {
		p, err := Parse("x", f, Target{Arch: tt.arch})
		if err != nil {
			t.Fatalf("arch %q: %v", tt.arch, err)
		}
		if !containsStr(p.Build.Produces, "drv.sys") {
			t.Errorf("arch %q: Produces = %v, want the shared drv.sys", tt.arch, p.Build.Produces)
		}
		if got := strings.Join(p.Build.Requires, ","); got != tt.wantReq {
			t.Errorf("arch %q: Requires = %q, want %q", tt.arch, got, tt.wantReq)
		}
		if p.Build.Command != tt.wantCmd {
			t.Errorf("arch %q: Command = %q, want %q", tt.arch, p.Build.Command, tt.wantCmd)
		}
	}
}

// TestParseBuildVariantWithoutBase covers a [Build.<arch>] written without the [Build]
// it varies. Read as "not build-capable" it would be silent: the binary never compiled,
// and the first symptom a missing-file error from the tree assembler, nowhere near the
// cause. A build-number variant is the same mistake and is caught the same way.
func TestParseBuildVariantWithoutBase(t *testing.T) {
	const head = "[Version]\nSignature=\"$Windows NT$\"\n[PEBuilder]\nName=\"X\"\n"
	for _, body := range []string{
		"[Build.amd64]\nRequires = x86_64-w64-mingw32-gcc\nProduces = drv.sys\n",
		"[Build.i386]\nProduces = drv.sys\n",
		"[Build.2600]\nProduces = drv.sys\n",
	} {
		f, err := inf.Parse([]byte(head + body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse("x", f, Target{Arch: "amd64"}); err == nil {
			t.Errorf("a variant without a base [Build] was accepted:\n%s", body)
		}
	}
	// A base [Build] alone, and a base with variants, both stay valid.
	for _, body := range []string{
		"[Build]\nProduces = drv.sys\n",
		"[Build]\nProduces = drv.sys\n[Build.amd64]\nCommand = make ARCH=amd64\n",
	} {
		f, _ := inf.Parse([]byte(head + body))
		if _, err := Parse("x", f, Target{Arch: "amd64"}); err != nil {
			t.Errorf("valid [Build] rejected: %v\n%s", err, body)
		}
	}
}

func TestParseBuildCommandVerbatim(t *testing.T) {
	// The command is taken verbatim: quotes and commas survive (they would be
	// stripped/truncated by INF field splitting).
	f, _ := inf.Parse([]byte("[Version]\nSignature=\"$Windows NT$\"\n[PEBuilder]\nName=\"X\"\n" +
		"[Build]\nCommand = gcc -DV=\"1,2\" -o t.exe t.c\n"))
	p, err := Parse("x", f, Target{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Build.Command != `gcc -DV="1,2" -o t.exe t.c` {
		t.Errorf("Command = %q, want the verbatim command with quotes and comma intact", p.Build.Command)
	}
}

func TestParseBuildDefaultCommand(t *testing.T) {
	f, _ := inf.Parse([]byte("[Version]\nSignature=\"$Windows NT$\"\n[PEBuilder]\nName=\"X\"\n[Build]\nProduces=a.exe\n"))
	p, err := Parse("x", f, Target{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Build.Command != "make" {
		t.Errorf("default Command = %q, want make", p.Build.Command)
	}
}

// buildPlugin makes a Discovered whose source directory holds source.c and which
// declares the given [Build] spec.
func buildPlugin(t *testing.T, spec BuildSpec) *Discovered {
	t.Helper()
	return buildPluginWithFile(t, "", nil, spec)
}

// buildPluginWithFile is buildPlugin with an extra file shipped in the plugin's directory,
// for a build command that needs an input it did not compile itself.
func buildPluginWithFile(t *testing.T, name string, data []byte, spec BuildSpec) *Discovered {
	t.Helper()
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "source.c"), []byte("int main(){}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if name != "" {
		if err := os.WriteFile(filepath.Join(srcDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &Discovered{
		Name:  "demo",
		FS:    os.DirFS(srcDir),
		Units: []*Plugin{{Name: "demo", Build: spec}},
	}
}

// TestParseBuildMarksMissingArchVariant checks which plugins are flagged as unbuildable for
// the target architecture — the flag RunBuild refuses on (TestRunBuildRejectsMissingArchVariant
// covers the refusal itself). Parsing must stay tolerant: every case here has to PARSE, since
// a parse error would drop the plugin from discovery entirely.
func TestParseBuildMarksMissingArchVariant(t *testing.T) {
	const head = "[Version]\nSignature=\"$Windows NT$\"\n[PEBuilder]\nName=\"X\"\n"
	const onlyI386 = "[Build]\nProduces = drv.sys\n[Build.i386]\nRequires = i686-w64-mingw32-gcc\nCommand = make ARCH=i386\n"

	for _, tt := range []struct {
		name, body, arch, want string
	}{
		{"scoped to i386, built for amd64", onlyI386, "amd64", "amd64"},
		{"scoped to i386, built for i386", onlyI386, "i386", ""},
		// An unscoped [Build] applies to every architecture and is never flagged.
		{"unscoped", "[Build]\nRequires = make\nProduces = drv.sys\n", "amd64", ""},
		// A build-number variant is not architecture scoping and must not trigger the rule.
		{"build-number variant only", "[Build]\nProduces = drv.sys\n[Build.2600]\nCommand = make x\n", "amd64", ""},
		// An unset architecture resolves to i386, matching folders and action sections.
		{"unset arch resolves to i386", onlyI386, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, err := parseTargetArch(t, head+tt.body, tt.arch)
			if err != nil {
				t.Fatalf("must still parse (a parse error drops the plugin from discovery): %v", err)
			}
			if p.Build.MissingArchVariant != tt.want {
				t.Errorf("MissingArchVariant = %q, want %q", p.Build.MissingArchVariant, tt.want)
			}
		})
	}
}

func parseTargetArch(t *testing.T, src, arch string) (*Plugin, error) {
	t.Helper()
	f, err := inf.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return Parse("x", f, Target{Arch: arch})
}

// fakePE returns the bytes of a file that is a valid enough PE for a machine-type check:
// the MZ stamp, an e_lfanew pointing at the PE signature, and the COFF Machine field.
func fakePE(machine uint16) []byte {
	b := make([]byte, 0x50)
	b[0], b[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(b[0x3c:], 0x40)
	copy(b[0x40:], []byte{'P', 'E', 0, 0})
	binary.LittleEndian.PutUint16(b[0x44:], machine)
	return b
}

// peWithImports returns a minimal, self-authored PE32 image whose static import table names
// modules — enough for checkCRT to read. It mirrors the fixture pewalk's tests use: one
// .idata section holding the import descriptors, their thunks, and the DLL names.
func peWithImports(modules ...string) []byte {
	const (
		peOff      = 0x40
		sectionRVA = 0x1000
		rawStart   = 0x200
		optHdrSize = 0xE0
	)
	idtSize := (len(modules) + 1) * 20
	heapRVA := uint32(sectionRVA + idtSize)

	var heap []byte
	appendDLL := func(mod string) (thunkRVA, nameRVA uint32) {
		hintRVA := heapRVA + uint32(len(heap))
		heap = append(heap, 0, 0) // hint
		heap = append(heap, mod...)
		heap = append(heap, 0)
		if len(heap)%2 == 1 {
			heap = append(heap, 0)
		}
		thunkRVA = heapRVA + uint32(len(heap))
		heap = binary.LittleEndian.AppendUint32(heap, hintRVA)
		heap = binary.LittleEndian.AppendUint32(heap, 0)
		nameRVA = heapRVA + uint32(len(heap))
		heap = append(heap, mod...)
		heap = append(heap, 0)
		if len(heap)%2 == 1 {
			heap = append(heap, 0)
		}
		return thunkRVA, nameRVA
	}

	var idt []byte
	for _, mod := range modules {
		thunkRVA, nameRVA := appendDLL(mod)
		idt = binary.LittleEndian.AppendUint32(idt, thunkRVA) // OriginalFirstThunk
		idt = binary.LittleEndian.AppendUint32(idt, 0)        // TimeDateStamp
		idt = binary.LittleEndian.AppendUint32(idt, 0)        // ForwarderChain
		idt = binary.LittleEndian.AppendUint32(idt, nameRVA)  // Name
		idt = binary.LittleEndian.AppendUint32(idt, thunkRVA) // FirstThunk
	}
	idt = append(idt, make([]byte, 20)...) // null descriptor
	idata := append(idt, heap...)

	rawSize := (uint32(len(idata)) + rawStart - 1) &^ uint32(rawStart-1)
	buf := make([]byte, rawStart+int(rawSize))

	buf[0], buf[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:], peOff)
	copy(buf[peOff:], "PE\x00\x00")
	coff := peOff + 4
	binary.LittleEndian.PutUint16(buf[coff:], 0x014c) // Machine i386
	binary.LittleEndian.PutUint16(buf[coff+2:], 1)    // NumberOfSections
	binary.LittleEndian.PutUint16(buf[coff+16:], optHdrSize)
	binary.LittleEndian.PutUint16(buf[coff+18:], 0x0102) // EXECUTABLE_IMAGE | 32BIT_MACHINE

	opt := coff + 20
	binary.LittleEndian.PutUint16(buf[opt:], 0x010b) // Magic PE32
	binary.LittleEndian.PutUint32(buf[opt+16:], sectionRVA)
	binary.LittleEndian.PutUint32(buf[opt+20:], sectionRVA)
	binary.LittleEndian.PutUint32(buf[opt+28:], 0x400000) // ImageBase
	binary.LittleEndian.PutUint32(buf[opt+32:], 0x1000)   // SectionAlignment
	binary.LittleEndian.PutUint32(buf[opt+36:], rawStart) // FileAlignment
	binary.LittleEndian.PutUint16(buf[opt+40:], 4)        // MajorOperatingSystemVersion
	binary.LittleEndian.PutUint16(buf[opt+48:], 4)        // MajorSubsystemVersion
	sizeOfImage := (sectionRVA + uint32(len(idata)) + 0xfff) &^ 0xfff
	binary.LittleEndian.PutUint32(buf[opt+56:], sizeOfImage)
	binary.LittleEndian.PutUint32(buf[opt+60:], rawStart) // SizeOfHeaders
	binary.LittleEndian.PutUint16(buf[opt+68:], 3)        // Subsystem console
	binary.LittleEndian.PutUint32(buf[opt+92:], 16)       // NumberOfRvaAndSizes

	dirs := opt + 96
	binary.LittleEndian.PutUint32(buf[dirs+8:], sectionRVA)       // import directory RVA
	binary.LittleEndian.PutUint32(buf[dirs+12:], uint32(idtSize)) // import directory size

	sec := opt + optHdrSize
	copy(buf[sec:], ".idata\x00\x00")
	binary.LittleEndian.PutUint32(buf[sec+8:], uint32(len(idata))) // VirtualSize
	binary.LittleEndian.PutUint32(buf[sec+12:], sectionRVA)        // VirtualAddress
	binary.LittleEndian.PutUint32(buf[sec+16:], rawSize)           // SizeOfRawData
	binary.LittleEndian.PutUint32(buf[sec+20:], rawStart)          // PointerToRawData
	binary.LittleEndian.PutUint32(buf[sec+36:], 0xC0000040)

	copy(buf[rawStart:], idata)
	return buf
}

// TestMachineForCoversEveryArch pins the two architecture lists together. checkMachine
// returns nil for any architecture missing from machineFor, so adding one to
// source.archFolders — the natural single place to add an architecture, and what decides
// which [Build.<arch>] sections are recognised — would silently disable the
// wrong-architecture guard for exactly the newest and least-tested target. Nothing else
// connects the two: they live in different packages and neither fails to compile.
func TestMachineForCoversEveryArch(t *testing.T) {
	for _, folder := range source.ArchFolders() {
		arch := folder // the folder name is the arch name for every architecture so far
		if _, ok := machineFor[arch]; !ok {
			t.Errorf("machineFor has no entry for architecture %q, so a build for it would "+
				"skip the wrong-architecture check entirely", arch)
		}
	}
	// A literal expectation too, so an emptied ArchFolders() cannot make the loop above
	// vacuous and leave this test green while checking nothing.
	if machineFor["amd64"] != 0x8664 || machineFor["i386"] != 0x014c {
		t.Errorf("machineFor = %v, want i386 0x014c and amd64 0x8664", machineFor)
	}
}

// TestRunBuildRejectsMissingArchVariant checks that a plugin scoping its build by
// architecture without a variant for the target is refused when BUILT, and — the point of
// the altitude — still parses, so it stays discoverable and describable. Refusing it at
// parse time would drop it from the search path entirely (Discover skips a manifest that
// fails to parse), so a manifest naming it would report "plugin not found" rather than the
// real reason, and `plugins list` would omit it.
func TestRunBuildRejectsMissingArchVariant(t *testing.T) {
	const src = "[Version]\nSignature=\"$Windows NT$\"\n[PEBuilder]\nName=\"X\"\n" +
		"[Build]\nProduces = drv.sys\n[Build.i386]\nRequires = i686-w64-mingw32-gcc\nCommand = make ARCH=i386\n"
	f, err := inf.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse("demo", f, Target{Arch: "amd64"})
	if err != nil {
		t.Fatalf("an i386-only plugin must still PARSE for an amd64 target: %v", err)
	}
	if p.Build.MissingArchVariant != "amd64" {
		t.Errorf("MissingArchVariant = %q, want amd64", p.Build.MissingArchVariant)
	}

	d := &Discovered{Name: "demo", FS: os.DirFS(t.TempDir()), Units: []*Plugin{p}}
	_, err = RunBuild(context.Background(), d, t.TempDir(), "amd64")
	if err == nil {
		t.Fatal("building a plugin with no [Build.amd64] for an amd64 target was accepted")
	}
	if !strings.Contains(err.Error(), "amd64") || !strings.Contains(err.Error(), "demo") {
		t.Errorf("error %q should name both the plugin and the architecture", err)
	}

	// The architecture it does declare builds normally.
	pi386, err := Parse("demo", f, Target{Arch: "i386"})
	if err != nil {
		t.Fatal(err)
	}
	if pi386.Build.MissingArchVariant != "" {
		t.Errorf("MissingArchVariant = %q for the declared architecture, want empty",
			pi386.Build.MissingArchVariant)
	}
}

// TestRunBuildRejectsWrongArchOutput checks that a build whose output is for the wrong
// architecture fails loudly. Nothing else catches it: make decides by timestamp and no
// plugin Makefile makes its outputs depend on ARCH, so building for one architecture and
// then another in the same directory leaves the first one's binary in place. The staged
// binary would simply not run, with nothing in the build output explaining why.
func TestRunBuildRejectsWrongArchOutput(t *testing.T) {
	for _, tt := range []struct {
		name, arch string
		machine    uint16
		wantErr    bool
	}{
		{"amd64 output for an i386 build", "i386", 0x8664, true},
		{"i386 output for an amd64 build", "amd64", 0x014c, true},
		{"i386 output for an i386 build", "i386", 0x014c, false},
		{"amd64 output for an amd64 build", "amd64", 0x8664, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The image is shipped in the plugin's own directory, which RunBuild
			// materializes into the build dir, so the command is a plain copy and the
			// test depends on nothing beyond sh.
			d := buildPluginWithFile(t, "image.bin", fakePE(tt.machine), BuildSpec{
				Present:  true,
				Requires: []string{"sh"},
				Produces: []string{"out.exe"},
				Command:  "cp image.bin out.exe",
			})
			_, err := RunBuild(context.Background(), d, t.TempDir(), tt.arch)
			if tt.wantErr && err == nil {
				t.Errorf("a %#04x image was accepted for a %s build", tt.machine, tt.arch)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("a matching image was rejected: %v", err)
			}
		})
	}
}

// TestRunBuildRejectsUCRTOutput checks that a produced PE importing the Universal CRT is
// rejected while one importing the system msvcrt.dll (or no DLLs at all) builds. A
// UCRT-default MinGW-w64 toolchain links api-ms-win-crt-*.dll unless the build pins
// msvcrt with -mcrtdll=msvcrt-os; XP and Server 2003 lack those modules, so a binary
// carrying them cannot load there. This is the backstop for a toolchain too old to know
// the flag and for a plugin Makefile that forgets it.
func TestRunBuildRejectsUCRTOutput(t *testing.T) {
	for _, tt := range []struct {
		name, module string
		wantErr      bool
	}{
		{"UCRT import", "api-ms-win-crt-runtime-l1-1-0.dll", true},
		{"UCRT import in another case", "API-MS-WIN-CRT-HEAP-L1-1-0.DLL", true},
		{"system msvcrt import", "msvcrt.dll", false},
		{"no imports", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var img []byte
			if tt.module == "" {
				img = peWithImports()
			} else {
				img = peWithImports(tt.module)
			}
			// Shipped in the plugin's directory and copied, so the build needs only sh.
			d := buildPluginWithFile(t, "image.bin", img, BuildSpec{
				Present:  true,
				Requires: []string{"sh"},
				Produces: []string{"out.exe"},
				Command:  "cp image.bin out.exe",
			})
			_, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
			if tt.wantErr {
				if err == nil {
					t.Fatalf("a binary importing %s was accepted", tt.module)
				}
				if !strings.Contains(err.Error(), "demo") ||
					!strings.Contains(strings.ToLower(err.Error()), "api-ms-win-crt-") {
					t.Errorf("error %q should name the plugin and the UCRT module", err)
				}
				return
			}
			if err != nil {
				t.Errorf("a binary importing %q was rejected: %v", tt.module, err)
			}
		})
	}
}

// A produced file that is not a PE at all has no machine type and must pass unremarked.
func TestRunBuildIgnoresNonPEOutput(t *testing.T) {
	d := buildPlugin(t, BuildSpec{
		Present:  true,
		Requires: []string{"sh"},
		Produces: []string{"out.txt"},
		Command:  "printf 'just text' > out.txt",
	})
	if _, err := RunBuild(context.Background(), d, t.TempDir(), "amd64"); err != nil {
		t.Errorf("a non-PE output was rejected: %v", err)
	}
}

func TestRunBuildSuccess(t *testing.T) {
	d := buildPlugin(t, BuildSpec{
		Present:  true,
		Requires: []string{"sh"},
		Produces: []string{"out.txt"},
		Command:  "printf built > out.txt",
	})

	built, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
	if err != nil {
		t.Fatal(err)
	}
	if built == nil {
		t.Fatal("RunBuild returned nil for a build-capable plugin")
	}
	if !built.Produces["out.txt"] {
		t.Errorf("Produces = %v, want out.txt", built.Produces)
	}
	got, err := fs.ReadFile(built.Dir, "out.txt")
	if err != nil {
		t.Fatalf("read produced file: %v", err)
	}
	if string(got) != "built" {
		t.Errorf("produced file = %q, want built", got)
	}
}

func TestRunBuildDoesNotTouchSource(t *testing.T) {
	// The build runs in a materialized copy, so the plugin's own directory is untouched.
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "source.c"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &Discovered{
		Name: "demo",
		FS:   os.DirFS(srcDir),
		Units: []*Plugin{{Name: "demo", Build: BuildSpec{
			Present: true, Produces: []string{"out.txt"}, Command: "printf x > out.txt",
		}}},
	}
	if _, err := RunBuild(context.Background(), d, t.TempDir(), "i386"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(srcDir, "out.txt")); err == nil {
		t.Error("RunBuild wrote into the plugin's own source directory")
	}
}

func TestRunBuildNoSection(t *testing.T) {
	d := &Discovered{Name: "plain", Units: []*Plugin{{Name: "plain"}}}
	built, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
	if err != nil || built != nil {
		t.Fatalf("RunBuild on a [Build]-less plugin = (%v, %v), want (nil, nil)", built, err)
	}
}

func TestRunBuildMissingTool(t *testing.T) {
	d := buildPlugin(t, BuildSpec{
		Present:  true,
		Requires: []string{"definitely-not-a-real-tool-xyzzy"},
		Produces: []string{"out.txt"},
		Command:  "printf x > out.txt",
	})
	_, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
	if err == nil {
		t.Fatal("RunBuild with a missing required tool returned no error")
	}
	if !strings.Contains(err.Error(), "demo") || !strings.Contains(err.Error(), "xyzzy") {
		t.Errorf("error %q should name the plugin and the missing tool", err)
	}
}

func TestRunBuildProducesCaseTolerant(t *testing.T) {
	// The plugin declares OUT.TXT but the command emits out.txt; the existence check
	// tolerates the case difference, matching how the tree reads the origin.
	d := buildPlugin(t, BuildSpec{
		Present:  true,
		Produces: []string{"OUT.TXT"},
		Command:  "printf x > out.txt",
	})
	if _, err := RunBuild(context.Background(), d, t.TempDir(), "i386"); err != nil {
		t.Errorf("case-mismatched Produces failed: %v", err)
	}
}

func TestRunBuildNilFS(t *testing.T) {
	// A build-capable plugin with no source directory is a clean error, not a panic.
	d := &Discovered{Name: "x", Units: []*Plugin{{Name: "x", Build: BuildSpec{Present: true, Command: "true"}}}}
	if _, err := RunBuild(context.Background(), d, t.TempDir(), "i386"); err == nil {
		t.Error("RunBuild with a nil FS returned no error")
	}
}

func TestRunBuildMissingProduces(t *testing.T) {
	d := buildPlugin(t, BuildSpec{
		Present:  true,
		Produces: []string{"never-made.exe"},
		Command:  "true",
	})
	_, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
	if err == nil {
		t.Fatal("RunBuild that did not produce its file returned no error")
	}
	if !strings.Contains(err.Error(), "never-made.exe") {
		t.Errorf("error %q should name the missing produced file", err)
	}
}

// TestRunBuildProvidesBuildSupport checks the contract a plugin's Makefile relies on: the
// engine materializes the shared VERSIONINFO template into the build directory, and passes
// the attribution values — including the numeric FILEVERSION, which is derived in Go
// precisely so no plugin has to get it right in shell.
//
// A plugin builds from a copy of only its own directory, so if this stopped happening the
// symptom would be every build-capable plugin failing at once on a missing prerequisite —
// or, worse, quietly producing binaries with no version resource.
func TestRunBuildProvidesBuildSupport(t *testing.T) {
	// A build that records what it was handed: the materialized support files, then the
	// environment it ran with. No ';' — an INF reads that as a comment, which would
	// silently truncate the command rather than fail.
	const src = "[Version]\nSignature=\"$Windows NT$\"\n[PEBuilder]\nName=\"X\"\n" +
		"[Build]\nProduces = out.txt\n" +
		"Command = cat pebuild/version.rc pebuild/common.mk > out.txt && env >> out.txt\n"
	f, err := inf.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse("demo", f, Target{Arch: "i386"})
	if err != nil {
		t.Fatal(err)
	}

	d := &Discovered{Name: "demo", FS: os.DirFS(t.TempDir()), Units: []*Plugin{p}}
	built, err := RunBuild(context.Background(), d, t.TempDir(), "i386")
	if err != nil {
		t.Fatalf("RunBuild: %v", err)
	}
	out, err := fs.ReadFile(built.Dir, "out.txt")
	if err != nil {
		t.Fatalf("read build output: %v", err)
	}
	got := string(out)

	// The template is there and is the real one, not an empty file.
	if !strings.Contains(got, "VS_VERSION_INFO VERSIONINFO") {
		t.Errorf("pebuild/version.rc was not materialized into the build dir; got:\n%s", got)
	}
	// So is every other file in .shared — the shared make settings each plugin Makefile
	// includes. Without it a plugin build finds no compiler and stops, so the check is for
	// the sentinel the Makefiles test rather than merely a non-empty file.
	if !strings.Contains(got, "PEBUILD_COMMON := 1") {
		t.Errorf("pebuild/common.mk was not materialized into the build dir; got:\n%s", got)
	}
	// Each value reaches the build, and the quad matches what buildinfo derived rather
	// than a literal — so a change to the derivation cannot pass this by accident.
	for _, want := range []string{
		"PEBUILD_VERSION_NUM=" + buildinfo.VersionQuad(),
		"PEBUILD_VERSION=" + buildinfo.Version,
		"PEBUILD_COMPANY=" + buildinfo.Company,
		"PEBUILD_PRODUCT=" + buildinfo.Product,
		"PEBUILD_COPYRIGHT=" + buildinfo.Copyright,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("build did not receive %q; got:\n%s", want, got)
		}
	}
}
