package cli

import (
	"image"
	"strings"

	"github.com/VaalaCat/go-desktop/frame"
)

// bitmapText 用内置 ASCII 点阵绘制文本。
func bitmapText(b *frame.Buffer, p image.Point, text string, scale int, rgb uint32) {
	// 1. 按行绘制每个字符的五列像素。
	for _, ch := range text {
		if p.X >= b.Width {
			break
		}
		glyph := "0004000"
		if ch >= ' ' && ch <= '~' {
			glyph = ascii5x7[ch-' ']
		}
		for y, row := range glyph {
			bits := strings.IndexRune("0123456789abcdefghijklmnopqrstuv", row)
			for x := range 5 {
				if bits&(1<<(4-x)) != 0 {
					left, top := p.X+x*scale, p.Y+y*scale
					fill(b, image.Rect(left, top, left+scale, top+scale), rgb)
				}
			}
		}
		p.X += 6 * scale
	}
}

// ASCII 32–126；每个字符的七行分别由一个五位数表示。
var ascii5x7 = [...]string{
	"0000000", "4444404", "aa00000", "aavafa0", "4fkgf1u", "op248j3", "8kki9i1", "4400000",
	"2488842", "8422248", "0a4va00", "044v440", "0000448", "000v000", "0000004", "112488g",
	"ehjlphe", "4c4444e", "eh1248v", "u12411u", "26aiv22", "vgug11u", "68guhhe", "v124888",
	"ehhehhe", "ehhf12c", "0040040", "0040048", "248g842", "00v0v00", "8421248", "eh12404",
	"ehjllge", "ehhvhhh", "uhhuhhu", "fgggggf", "shhhhhs", "vgguggv", "vgguggg", "fggnhhf",
	"hhhvhhh", "e44444e", "7222iic", "hikokih", "ggggggv", "hrllhhh", "hpjlhhh", "ehhhhhe",
	"uhhuggg", "ehhhlid", "uhhukih", "fgge11u", "v444444", "hhhhhhe", "hhhhha4", "hhhllla",
	"hha4ahh", "hha4444", "v1248gv", "e88888e", "gg84211", "e22222e", "4ah0000", "000000v",
	"8400000", "00e1fhf", "ggmhhhu", "00fgggf", "11dhhhf", "00ehvge", "68ugggg", "0fhhf1e",
	"ggmhhhh", "40c444e", "06222ic", "ggikoki", "c44444e", "00qlllh", "00mhhhh", "00ehhhe",
	"00uhhug", "00fhhf1", "00mpggg", "00fge1u", "8u88886", "00hhhhd", "00hhha4", "00hhlla",
	"00ha4ah", "00hha48", "00v248v", "248o842", "4444444", "8423248", "00ql000",
}
