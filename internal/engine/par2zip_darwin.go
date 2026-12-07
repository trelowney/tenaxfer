//go:build darwin

package engine

import _ "embed"

//go:embed par2bin/par2cmdline-turbo-1.5.0-macos-universal.zip
var par2Zip []byte

const (
	par2Name      = "par2"
	par2Dst       = "par2-1.5.0"
	par2ExeSHA256 = "18ec149082276420fbd8b843cdcb7aa15e065a4b97fa2205a638ec562a5658af"
)
