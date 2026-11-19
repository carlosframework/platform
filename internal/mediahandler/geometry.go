package mediahandler

// The output box: video-720p is at most 1280x720 in either orientation
// (spec §5.1).
const (
	boxLong  = 1280
	boxShort = 720
)

// targetSize is the video output's size (and the poster's) for a w x h
// source with the display rotation rotation (probeFacts.Rotation: one
// of -90, 0, 90, 180). ffmpeg applies the rotation before the scale
// filter (autorotate), so a quarter turn swaps the sides first. The box
// is 1280x720 for a landscape or square picture and 720x1280 for a
// portrait one. A picture inside the box keeps its size (never
// upscaled); a larger one is scaled to touch the box on its limiting
// side, aspect kept, in integer arithmetic only. Each side is then
// rounded down to even (yuv420p's chroma), and is at least 2.
func targetSize(w, h, rotation int) (ow, oh int) {
	if rotation == 90 || rotation == -90 || rotation == 270 || rotation == -270 {
		w, h = h, w
	}
	w, h = max(w, 1), max(h, 1)
	bw, bh := boxLong, boxShort
	if w < h {
		bw, bh = boxShort, boxLong
	}
	switch {
	case w <= bw && h <= bh:
		ow, oh = w, h
	case int64(w)*int64(bh) > int64(h)*int64(bw):
		// Width-limited.
		ow, oh = bw, int(int64(h)*int64(bw)/int64(w))
	default:
		ow, oh = int(int64(w)*int64(bh)/int64(h)), bh
	}
	return max(ow&^1, 2), max(oh&^1, 2)
}
