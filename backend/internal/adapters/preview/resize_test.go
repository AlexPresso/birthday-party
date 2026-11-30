package preview

import (
	"image"
	"image/color"
	"slices"
	"testing"
)

func gray(width int, values ...uint8) *image.Gray {
	return &image.Gray{Pix: values, Stride: width, Rect: image.Rect(0, 0, width, len(values)/width)}
}

func TestFitKeepsProportionsAndNeverEnlarges(t *testing.T) {
	for _, test := range []struct{ width, height, wantWidth, wantHeight int }{
		{1600, 1200, 720, 540},
		{900, 1300, 498, 720},
		{1237, 733, 720, 426},
		{720, 720, 720, 720},
		{300, 200, 300, 200},
		{3000, 40, 720, 9},
		{41, 2900, 10, 720},
		{4000, 1, 720, 1},
	} {
		got := Fit(image.NewGray(image.Rect(0, 0, test.width, test.height)), 720).Bounds()
		if got != image.Rect(0, 0, test.wantWidth, test.wantHeight) {
			t.Errorf("%d × %d fits as %v, want %d × %d", test.width, test.height, got.Size(), test.wantWidth, test.wantHeight)
		}
	}
}

func TestShrinkingAveragesThePixelsEachResultPixelCovers(t *testing.T) {
	reds := func(img *image.RGBA) []uint8 {
		var values []uint8
		for i := 0; i < len(img.Pix); i += 4 {
			values = append(values, img.Pix[i])
		}
		return values
	}
	// Two whole blocks of four pixels.
	blocks := gray(4,
		0, 100, 200, 60,
		20, 40, 80, 20)
	if got := reds(Resize(blocks, blocks.Bounds(), 2, 1)); !slices.Equal(got, []uint8{40, 90}) {
		t.Errorf("whole blocks average to %v", got)
	}
	// The middle pixel is shared by both result pixels, half each.
	shared := gray(3, 0, 90, 240)
	if got := reds(Resize(shared, shared.Bounds(), 2, 1)); !slices.Equal(got, []uint8{30, 190}) {
		t.Errorf("a shared pixel averages to %v", got)
	}
	// The same vertically.
	column := gray(1, 0, 90, 240)
	if got := reds(Resize(column, column.Bounds(), 1, 2)); !slices.Equal(got, []uint8{30, 190}) {
		t.Errorf("a shared row averages to %v", got)
	}
	// Only the requested area counts, and an unchanged size copies it.
	if got := reds(Resize(blocks, image.Rect(1, 0, 3, 2), 1, 1)); !slices.Equal(got, []uint8{105}) {
		t.Errorf("an inner area averages to %v", got)
	}
	if got := reds(Resize(blocks, image.Rect(2, 0, 4, 2), 2, 2)); !slices.Equal(got, []uint8{200, 60, 80, 20}) {
		t.Errorf("an area kept at its size became %v", got)
	}
}

func TestTransparentPixelsDoNotTintTheirNeighbours(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	source.SetNRGBA(0, 0, color.NRGBA{R: 255, A: 255})
	source.SetNRGBA(1, 0, color.NRGBA{G: 255}) // Green, but invisible.
	if got := Resize(source, source.Bounds(), 1, 1).RGBAAt(0, 0); got != (color.RGBA{R: 128, A: 128}) {
		t.Fatalf("half transparent red became %+v", got)
	}
}

func TestSmallImagesAreEnlarged(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 2, 2))
	source.SetRGBA(0, 0, color.RGBA{R: 255, A: 255})
	source.SetRGBA(1, 1, color.RGBA{B: 255, A: 255})
	got := Resize(source, source.Bounds(), 8, 8)
	if got.Bounds() != image.Rect(0, 0, 8, 8) || got.RGBAAt(0, 0) != (color.RGBA{R: 255, A: 255}) || got.RGBAAt(7, 7) != (color.RGBA{B: 255, A: 255}) {
		t.Fatalf("enlarged corners are %+v and %+v in %v", got.RGBAAt(0, 0), got.RGBAAt(7, 7), got.Bounds())
	}
}

func TestOrientationShowsStoredPixelsTheRightWayUp(t *testing.T) {
	// Stored as two columns and three rows:
	//   1 2
	//   3 4
	//   5 6
	stored := image.NewRGBA(image.Rect(0, 0, 2, 3))
	for i := range 6 {
		stored.Pix[4*i] = uint8(i + 1)
	}
	for orientation, want := range map[Orientation]struct {
		width  int
		values []uint8
	}{
		1: {2, []uint8{1, 2, 3, 4, 5, 6}},
		2: {2, []uint8{2, 1, 4, 3, 6, 5}},
		3: {2, []uint8{6, 5, 4, 3, 2, 1}},
		4: {2, []uint8{5, 6, 3, 4, 1, 2}},
		5: {3, []uint8{1, 3, 5, 2, 4, 6}},
		6: {3, []uint8{5, 3, 1, 6, 4, 2}},
		7: {3, []uint8{6, 4, 2, 5, 3, 1}},
		8: {3, []uint8{2, 4, 6, 1, 3, 5}},
	} {
		shown := orientation.Apply(stored)
		var values []uint8
		for i := 0; i < len(shown.Pix); i += 4 {
			values = append(values, shown.Pix[i])
		}
		if shown.Bounds().Dx() != want.width || !slices.Equal(values, want.values) {
			t.Errorf("orientation %d shows %v, %d wide; want %v, %d wide", orientation, values, shown.Bounds().Dx(), want.values, want.width)
		}
	}
}
