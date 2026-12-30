package notice

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

func icon(t *testing.T) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, 30, 30))
	m.SetNRGBA(15, 15, color.NRGBA{R: 7, G: 9, B: 18, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestALightPictureSitsOnATile(t *testing.T) {
	e := briefed()
	raw := icon(t)
	e.Brief.Pictures[0].Data, e.Brief.Pictures[1].Data = raw, raw
	l := Mail(e, "", central(t))
	m, err := png.Decode(bytes.NewReader(l.Pictures[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	at := func(x, y int) color.NRGBA { return color.NRGBAModel.Convert(m.At(x, y)).(color.NRGBA) }
	if got := at(15, 15); got != (color.NRGBA{R: 7, G: 9, B: 18, A: 255}) {
		t.Errorf("the picture is drawn as %v", got)
	}
	if got := at(3, 15); got != thingGround {
		t.Errorf("the tile is %v", got)
	}
	if got := at(0, 0); got.A != 0 {
		t.Errorf("the tile's corner is %v, not round", got)
	}
	if !bytes.Equal(l.Pictures[1].Data, raw) || !bytes.Equal(e.Brief.Pictures[0].Data, raw) {
		t.Error("the dark picture or the event itself was changed")
	}
}

func TestAPictureWithNoDarkPartnerIsLeftAlone(t *testing.T) {
	e := briefed()
	raw := icon(t)
	e.Brief.Pictures[0].Data = raw
	e.Brief.Blocks[1].Rows[0].Line[0].Dark = ""
	if l := Mail(e, "", central(t)); !bytes.Equal(l.Pictures[0].Data, raw) {
		t.Error("a picture that is worn in every light was tiled")
	}
}

func TestTheTileIsTheColorANameSitsOn(t *testing.T) {
	if !strings.Contains(looks["thing"].light, "background-color:#e7ebf3;") || thingGround != (color.NRGBA{R: 0xe7, G: 0xeb, B: 0xf3, A: 255}) {
		t.Error("the tile would show in a light letter")
	}
}
