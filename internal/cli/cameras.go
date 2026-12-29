package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"

	frigate "github.com/happyx94/frigate-client-go"
)

func camerasGroup() *group {
	return &group{
		name:     "cameras",
		aliases:  []string{"cam"},
		short:    "camera list with live stats, latest frame",
		commands: []*command{camerasList(), camerasSnapshot()},
	}
}

type cameraRow struct {
	Name             string  `json:"name"`
	CameraFPS        float64 `json:"camera_fps"`
	DetectionFPS     float64 `json:"detection_fps"`
	SkippedFPS       float64 `json:"skipped_fps"`
	DetectionEnabled bool    `json:"detection_enabled"`
	Online           bool    `json:"online"`
}

func camerasList() *command {
	return &command{
		name:  "list",
		short: "list cameras with their frame rates",
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 0, "no arguments"); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			cctx, cancel := a.call(ctx)
			defer cancel()
			names, err := c.CameraNames(cctx)
			if err != nil {
				return err
			}
			st, err := c.Stats(cctx)
			if err != nil {
				return err
			}
			rows := make([]cameraRow, 0, len(names))
			for _, n := range names {
				cs, ok := st.Cameras[n]
				rows = append(rows, cameraRow{
					Name: n, CameraFPS: cs.CameraFPS, DetectionFPS: cs.DetectionFPS, SkippedFPS: cs.SkippedFPS,
					DetectionEnabled: cs.DetectionEnabled, Online: ok && cs.CameraFPS > 0,
				})
			}
			sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
			if a.json {
				return printJSON(a.env.Stdout, rows)
			}
			t := newTable(a.env.Stdout, "CAMERA", "ONLINE", "FPS", "DETECT FPS", "SKIPPED", "DETECTION")
			for _, r := range rows {
				t.row(r.Name, yesNo(r.Online), fps(r.CameraFPS), fps(r.DetectionFPS), fps(r.SkippedFPS), onOff(r.DetectionEnabled))
			}
			return t.flush()
		},
	}
}

func fps(f float64) string { return fmt.Sprintf("%.1f", f) }

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func camerasSnapshot() *command {
	var (
		o               outFlags
		bbox, stamp     bool
		height, quality int
	)
	return &command{
		name:  "snapshot",
		args:  "CAMERA",
		short: "save the latest frame of a camera as JPEG",
		flags: func(fs *flag.FlagSet) {
			o.register(fs)
			fs.BoolVar(&bbox, "bbox", false, "draw boxes around tracked objects")
			fs.BoolVar(&stamp, "timestamp", false, "draw the timestamp")
			fs.IntVar(&height, "height", 0, "resize to this height in pixels")
			fs.IntVar(&quality, "quality", 0, "JPEG quality, 1 to 100")
		},
		run: func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
			if err := wantArgs(args, 1, "a camera name"); err != nil {
				return err
			}
			if quality < 0 || quality > 100 || height < 0 {
				return usagef("--quality is 1 to 100 and --height can't be negative")
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			opt := &frigate.SnapshotOptions{BoundingBox: bbox, Timestamp: stamp, Height: height, Quality: quality}
			def := args[0] + "-" + a.now().In(a.loc()).Format("20060102-150405") + ".jpg"
			return a.save(ctx, &o, def, func(ctx context.Context) (io.ReadCloser, error) {
				cctx, cancel := a.call(ctx)
				defer cancel()
				return bytesReader(c.LatestFrame(cctx, args[0], opt))
			})
		},
	}
}
