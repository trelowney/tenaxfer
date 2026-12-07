//go:build windows

package engine

import _ "embed"

//go:embed par2bin/par2cmdline-turbo-1.5.0-win-x64.zip
var par2Zip []byte

const (
	par2Name      = "par2.exe"
	par2Dst       = "par2-1.5.0.exe"
	par2ExeSHA256 = "36ce11d92c895a552485ba8cb1ad4b92ca62a00333f1aa6308daafbc371e69e9"
)
