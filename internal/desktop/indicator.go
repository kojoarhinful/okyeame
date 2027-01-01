package desktop

import (
	"math"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/shape"
	"github.com/jezek/xgb/xproto"
)

// runIndicator draws three moving bars beside the pointer while recording.
// It uses X11, for desktops other than GNOME.
func runIndicator(active func() bool) {
	c, err := xgb.NewConn()
	if err != nil {
		return
	}
	defer c.Close()
	if shape.Init(c) != nil {
		return
	}
	screen := xproto.Setup(c).DefaultScreen(c)
	win, err := xproto.NewWindowId(c)
	if err != nil {
		return
	}
	// Red, bypassing the window manager.
	xproto.CreateWindow(c, screen.RootDepth, win, screen.Root, 0, 0, 18, 18, 0, xproto.WindowClassInputOutput,
		screen.RootVisual, xproto.CwBackPixel|xproto.CwOverrideRedirect, []uint32{0xe5484d, 1})
	// An empty input shape lets clicks pass through.
	shape.Rectangles(c, shape.SoSet, shape.SkInput, 0, win, 0, 0, nil)
	shown := false
	for frame := 0; ; frame++ {
		time.Sleep(30 * time.Millisecond)
		if !active() {
			if shown {
				xproto.UnmapWindow(c, win)
				shown = false
			}
			continue
		}
		p, err := xproto.QueryPointer(c, screen.Root).Reply()
		if err != nil {
			return
		}
		var bars []xproto.Rectangle
		for i := 0; i < 3; i++ {
			h := 6 + int(10*math.Abs(math.Sin(float64(frame)/7+float64(i))))
			bars = append(bars, xproto.Rectangle{X: int16(i * 6), Y: int16((18 - h) / 2), Width: 3, Height: uint16(h)})
		}
		shape.Rectangles(c, shape.SoSet, shape.SkBounding, 0, win, 0, 0, bars)
		xproto.ConfigureWindow(c, win, xproto.ConfigWindowX|xproto.ConfigWindowY|xproto.ConfigWindowStackMode,
			[]uint32{uint32(p.RootX + 26), uint32(p.RootY + 26), xproto.StackModeAbove})
		if !shown {
			xproto.MapWindow(c, win)
			shown = true
		}
	}
}
