package thumb

// HEIC, decoded inside a WebAssembly sandbox.
//
// HEIC is an HEVC video frame in an ISO base media container. There is no
// pure-Go HEVC decoder and writing one is not a weekend; the working decoders
// are libheif and libde265, both C. Linking them with cgo would end the static
// binary, which is the thing that makes this server a single file an operator
// drops on a box.
//
// So the C library is compiled to WebAssembly and run under wazero, which is a
// pure-Go runtime. The binary stays static and cross-compiles as before, and
// the cost is about 6 MB of binary and a decode a few times slower than native.
//
// # The sandbox is a feature, not a tax
//
// libde265 parses hostile input: an HEIC arrives from anyone who can upload to
// a space, and video codecs are a historically rich source of memory-corruption
// bugs. Native, a bug there is remote code execution in the file server. Under
// WebAssembly the decoder cannot address memory outside its own linear heap, so
// the same bug is a failed decode and a 415.
//
// That is also why the decoder is pinned to WASM below. The library will
// happily use a system libheif.so through purego if it finds one, which is
// faster and gives up both properties -- the sandbox, and behaving identically
// on every machine rather than depending on what the host distribution ships.

import (
	"image"

	"github.com/gen2brain/heic"
)

func init() {
	// Never the host's shared library, even when one is installed. See above.
	heic.ForceWasmMode = true

	// The container is ISO base media, so every brand shares the same 'ftyp'
	// box at offset 4 and differs only in the brand that follows. '?' matches
	// any byte, which covers the leading box-size word.
	//
	// Registered rather than left to the library so this package decides which
	// brands it claims: 'mif1' in particular is a generic HEIF brand also used
	// by files this decoder cannot read, and claiming it means answering for
	// them.
	for _, brand := range []string{
		"heic", // the ordinary single image
		"heix", // 10-bit
		"heim", // multiview
		"heis", // scalable
		"hevc", // image sequence
		"hevx",
		"mif1", // generic HEIF; iPhone burst and depth captures use it
		"msf1",
	} {
		image.RegisterFormat("heic-"+brand, "????ftyp"+brand, heic.Decode, heic.DecodeConfig)
	}
}
