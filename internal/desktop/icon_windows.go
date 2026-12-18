package desktop

import (
	"encoding/binary"

	"asterism/internal/brand"
)

// icon is the .ico that the Windows tray takes: a one-image icon that holds
// the 32x32 PNG as is (supported since Windows Vista).
func icon() []byte {
	png := brand.PNGSize(32)
	ico := []byte{0, 0, 1, 0, 1, 0, 32, 32, 0, 0, 1, 0, 32, 0} // header + entry up to the bit count
	ico = binary.LittleEndian.AppendUint32(ico, uint32(len(png)))
	ico = binary.LittleEndian.AppendUint32(ico, 22) // the PNG starts after 6 + 16 bytes
	return append(ico, png...)
}
