package adbw

import (
	"strings"

	"github.com/boombuler/barcode/qr"

	"charm.land/lipgloss/v2"
)

// Always dark on white, whatever the terminal's theme: some scanners don't
// read inverted codes.
var stQR = lipgloss.NewStyle().Foreground(lipgloss.Color("#000000")).Background(lipgloss.Color("#ffffff"))

const quietZone = 2 // modules around the code

// renderQR draws a QR code with half blocks, two modules to a character.
func renderQR(text string) (string, error) {
	c, err := qr.Encode(text, qr.L, qr.Auto)
	if err != nil {
		return "", err
	}
	size := c.Bounds().Dx()
	dark := func(x, y int) bool {
		if x < 0 || y < 0 || x >= size || y >= size {
			return false
		}
		r, _, _, _ := c.At(x, y).RGBA()
		return r < 0x8000
	}
	var rows []string
	for y := -quietZone; y < size+quietZone; y += 2 {
		var b strings.Builder
		for x := -quietZone; x < size+quietZone; x++ {
			switch top, bottom := dark(x, y), dark(x, y+1); {
			case top && bottom:
				b.WriteRune('█')
			case top:
				b.WriteRune('▀')
			case bottom:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		rows = append(rows, stQR.Render(b.String()))
	}
	return strings.Join(rows, "\n"), nil
}
