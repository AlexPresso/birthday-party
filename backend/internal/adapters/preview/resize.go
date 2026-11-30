package preview

import (
	"image"
	"image/draw"

	xdraw "golang.org/x/image/draw"
)

// Fit returns img reduced to fit within side × side with its proportions kept.
// An image that already fits keeps its size.
func Fit(img image.Image, side int) *image.RGBA {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	switch {
	case width <= side && height <= side:
	case width >= height:
		width, height = side, max(1, height*side/width)
	default:
		width, height = max(1, width*side/height), side
	}
	return Resize(img, bounds, width, height)
}

// Resize returns the area of img scaled to width × height.
//
// Shrinking averages the source pixels each result pixel covers, reading one
// source row at a time: the scalers of x/image/draw would hold 32 bytes for
// every result column of every source row, more than the decoded photo itself.
// They only enlarge here, where the source is smaller than the small result.
func Resize(img image.Image, area image.Rectangle, width, height int) *image.RGBA {
	result := image.NewRGBA(image.Rect(0, 0, width, height))
	if area.Dx() < width || area.Dy() < height {
		xdraw.BiLinear.Scale(result, result.Bounds(), img, area, xdraw.Src, nil)
		return result
	}
	sourceWidth, sourceHeight := uint64(area.Dx()), uint64(area.Dy())
	columns, rows := uint64(width), uint64(height)
	// Lengths are counted in fractions that keep every weight a whole number:
	// a source pixel is `columns` wide and a result pixel `sourceWidth` wide,
	// so a result pixel sums weights of sourceWidth × sourceHeight.
	total := sourceWidth * sourceHeight
	row := image.NewRGBA(image.Rect(0, 0, area.Dx(), 1))
	sums := make([]uint64, 4*width)    // The current source row, reduced in width.
	current := make([]uint64, 4*width) // The result row being filled.
	next := make([]uint64, 4*width)    // What source rows already gave the one after.
	resultRow, edge := 0, sourceHeight
	for y := range area.Dy() {
		// The standard library converts each supported pixel layout to
		// premultiplied RGBA, which is what averaging transparent pixels needs.
		draw.Draw(row, row.Bounds(), img, image.Pt(area.Min.X, area.Min.Y+y), draw.Src)
		shrinkRow(sums, row.Pix, sourceWidth, columns)
		// The part of this source row below the result row's lower edge belongs
		// to the next result row.
		start := uint64(y) * rows
		below := max(start+rows, edge) - edge
		for i, sum := range sums {
			current[i] += sum * (rows - below)
			next[i] += sum * below
		}
		if start+rows < edge {
			continue
		}
		pixels := result.Pix[resultRow*result.Stride:]
		for i, sum := range current {
			pixels[i] = uint8((sum + total/2) / total)
		}
		current, next = next, current
		clear(next)
		resultRow++
		edge += sourceHeight
	}
	return result
}

// shrinkRow adds each source pixel of row to the result columns it covers,
// weighted by the covered width.
func shrinkRow(sums []uint64, row []uint8, sourceWidth, columns uint64) {
	clear(sums)
	column, edge := 0, sourceWidth
	for x := range sourceWidth {
		pixel := row[4*x : 4*x+4 : 4*x+4]
		start := x * columns
		after := max(start+columns, edge) - edge
		into := sums[column : column+4 : column+4]
		for channel, value := range pixel {
			into[channel] += uint64(value) * (columns - after)
		}
		if start+columns < edge {
			continue
		}
		column += 4
		edge += sourceWidth
		if after > 0 {
			into = sums[column : column+4 : column+4]
			for channel, value := range pixel {
				into[channel] += uint64(value) * after
			}
		}
	}
}
