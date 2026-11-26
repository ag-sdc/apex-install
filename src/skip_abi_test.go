package main

import (
	"os"
	"reflect"
	"testing"
)

func TestIsSatisfiedLibLevel(t *testing.T) {
	// 0 (0b000): Nothing skipped locally -> all Bionic, NDK, and VNDK libs are satisfied locally
	satisfiedAt0 := []string{"libc.so", "libm.so", "libdl.so", "liblog.so", "libvulkan.so", "libandroid.so", "libEGL.so", "libcutils.so", "libbase.so", "libhidlbase.so", "libutils.so"}
	for _, lib := range satisfiedAt0 {
		if !IsSatisfiedLibLevel(lib, 0, 0, nil) {
			t.Errorf("Mask 0 (0b000) should satisfy %s locally", lib)
		}
	}
	if IsSatisfiedLibLevel("libcompletely_custom_nonexistent.so", 0, 0, nil) {
		t.Errorf("Mask 0 should NOT satisfy unknown library")
	}

	// 1 (0b001): C=1 -> skip local VNDK (fetch online), keep Bionic & NDK local
	for _, lib := range []string{"libc.so", "liblog.so", "libvulkan.so"} {
		if !IsSatisfiedLibLevel(lib, 1, 0, nil) {
			t.Errorf("Mask 1 (0b001) should satisfy %s locally", lib)
		}
	}
	for _, lib := range []string{"libbase.so", "libhidlbase.so", "libutils.so"} {
		if IsSatisfiedLibLevel(lib, 1, 0, nil) {
			t.Errorf("Mask 1 (0b001) should NOT satisfy VNDK %s locally (should fetch online)", lib)
		}
	}

	// 2 (0b010): B=1 -> skip local leftover NDK (fetch online), keep Bionic & VNDK local
	for _, lib := range []string{"libc.so", "libbase.so"} {
		if !IsSatisfiedLibLevel(lib, 2, 0, nil) {
			t.Errorf("Mask 2 (0b010) should satisfy %s locally", lib)
		}
	}
	for _, lib := range []string{"liblog.so", "libvulkan.so", "libandroid.so", "libEGL.so", "libcutils.so"} {
		if IsSatisfiedLibLevel(lib, 2, 0, nil) {
			t.Errorf("Mask 2 (0b010) should NOT satisfy NDK %s locally", lib)
		}
	}

	// 3 (0b011): B=1, C=1 -> skip local NDK + VNDK, keep Bionic local
	if !IsSatisfiedLibLevel("libc.so", 3, 0, nil) {
		t.Errorf("Mask 3 (0b011) should satisfy libc.so locally")
	}
	for _, lib := range []string{"liblog.so", "libbase.so"} {
		if IsSatisfiedLibLevel(lib, 3, 0, nil) {
			t.Errorf("Mask 3 (0b011) should NOT satisfy %s locally", lib)
		}
	}

	// 4 (0b100): A=1 -> skip local Bionic, keep NDK & VNDK local
	for _, lib := range []string{"libc.so", "libm.so", "libdl.so", "libc++_shared.so"} {
		if IsSatisfiedLibLevel(lib, 4, 0, nil) {
			t.Errorf("Mask 4 (0b100) should NOT satisfy Bionic %s locally", lib)
		}
	}
	for _, lib := range []string{"liblog.so", "libbase.so"} {
		if !IsSatisfiedLibLevel(lib, 4, 0, nil) {
			t.Errorf("Mask 4 (0b100) should satisfy %s locally", lib)
		}
	}

	// 7 (0b111): A=1, B=1, C=1 -> skip all local ABIs (fetch everything online)
	for _, lib := range satisfiedAt0 {
		if IsSatisfiedLibLevel(lib, 7, 0, nil) {
			t.Errorf("Mask 7 (0b111) should NOT satisfy %s locally", lib)
		}
	}

	// Default IsSatisfiedLib should match Mask 0 (0b000)
	if !IsSatisfiedLib("libc.so") || !IsSatisfiedLib("liblog.so") || !IsSatisfiedLib("libbase.so") {
		t.Errorf("IsSatisfiedLib should satisfy libc.so, liblog.so, and libbase.so")
	}
}

func TestParseCustomSkipAbis(t *testing.T) {
	entries := []string{
		"/system/lib64/libcustom1.so",
		"libmapped.so:/vendor/lib/libactual.so",
		"libplain.so",
		"libcomma1.so,libcomma2.so,/path/to/libcomma3.so",
	}

	custom := parseCustomSkipAbis(entries)
	if custom == nil {
		t.Fatalf("expected non-nil map from parseCustomSkipAbis")
	}

	expectedLibs := []string{
		"libcustom1.so",
		"libmapped.so",
		"libplain.so",
		"libcomma1.so",
		"libcomma2.so",
		"libcomma3.so",
	}

	for _, lib := range expectedLibs {
		if !custom[lib] {
			t.Errorf("expected custom map to contain %s", lib)
		}
	}

	if custom["libnotthere.so"] {
		t.Errorf("unexpected library in custom map: libnotthere.so")
	}

	// Verify custom override works even at Mask 7 (0b111)
	if !IsSatisfiedLibLevel("libcustom1.so", 7, 0, custom) {
		t.Errorf("custom skip should satisfy libcustom1.so even at Mask 7")
	}
	if !IsSatisfiedLibLevel("libmapped.so", 7, 0, custom) {
		t.Errorf("custom skip should satisfy libmapped.so even at Mask 7")
	}
	if IsSatisfiedLibLevel("libc.so", 7, 0, custom) {
		t.Errorf("Mask 7 should NOT satisfy libc.so when not in custom list")
	}
}

func TestPreProcessArgsSkipAbiFlags(t *testing.T) {
	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{
			name:     "flags before install with skip-abi-level",
			input:    []string{"apexm", "--skip-abi-level", "1", "install", "foo"},
			expected: []string{"apexm", "--skip-abi-level", "1", "-S", "foo"},
		},
		{
			name:     "flags before install with skip-abi-custom",
			input:    []string{"apexm", "--skip-abi-custom", "/path/to/libfoo.so", "install", "bar"},
			expected: []string{"apexm", "--skip-abi-custom", "/path/to/libfoo.so", "-S", "bar"},
		},
		{
			name:     "flags before search with disable-skip-abis",
			input:    []string{"apexm", "--disable-skip-abis", "search", "baz"},
			expected: []string{"apexm", "--disable-skip-abis", "-S", "-s", "baz"},
		},
		{
			name:     "multiple custom flags before download",
			input:    []string{"apexm", "--skip-abi-custom", "lib1.so", "--skip-abi-custom", "lib2.so", "download", "qux"},
			expected: []string{"apexm", "--skip-abi-custom", "lib1.so", "--skip-abi-custom", "lib2.so", "-S", "-d", "qux"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			origArgs := os.Args
			defer func() { os.Args = origArgs }()

			os.Args = append([]string{}, tt.input...)
			preProcessArgs()

			if !reflect.DeepEqual(os.Args, tt.expected) {
				t.Errorf("preProcessArgs() = %v, want %v", os.Args, tt.expected)
			}
		})
	}
}
