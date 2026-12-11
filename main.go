package main

import (
	"flag"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	_ "github.com/richardwilkes/img_for_mapping/internal/webp"
	"github.com/richardwilkes/toolbox/v3/errs"
	"github.com/richardwilkes/toolbox/v3/xflag"
	"github.com/richardwilkes/toolbox/v3/xio"
	"github.com/richardwilkes/toolbox/v3/xos"
	"github.com/richardwilkes/toolbox/v3/xstrings"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
)

const cwebp = "cwebp"

var (
	sizeRegex = regexp.MustCompile(`(\d+)x(\d+)`)
	ppiRegex  = regexp.MustCompile(`@(\d+) ppi`)
)

type config struct {
	ForceSize           string
	InputPixelsPerInch  int
	OutputPixelsPerInch int
	Quality             int
	KeepGoing           bool
}

func main() {
	xos.AppName = "Image Processing for Mapping"
	xos.CopyrightStartYear = "2021"
	xos.CopyrightHolder = "Richard A. Wilkes"
	xos.AppVersion = "1.4"

	cfg := config{
		InputPixelsPerInch:  140,
		OutputPixelsPerInch: 0,
		Quality:             75,
	}
	flag.IntVar(&cfg.InputPixelsPerInch, "ppi", cfg.InputPixelsPerInch,
		"The expected pixels-per-inch of the image files")
	flag.IntVar(&cfg.OutputPixelsPerInch, "resize", cfg.OutputPixelsPerInch,
		"The desired output `ppi` of the image files. If 0, defaults to the input ppi")
	flag.IntVar(&cfg.Quality, "quality", cfg.Quality, "The desired quality")
	flag.BoolVar(&cfg.KeepGoing, "skip", cfg.KeepGoing,
		"Skip over image files that are invalid due to ppi or size mis-matches")
	flag.StringVar(&cfg.ForceSize, "force", cfg.ForceSize,
		"Force the output `dimensions` to be a specific grid size of the desired output ppi, e.g. '4x5'. When this option is set, the input ppi is ignored")
	xflag.AddVersionFlags()
	xflag.SetUsage(nil, "", "[path]...")
	xos.ExitIfErr(xflag.Parse())
	args := flag.Args()

	if _, err := exec.LookPath(cwebp); err != nil {
		xos.ExitWithMsg(cwebp + " is not installed")
	}

	if cfg.InputPixelsPerInch < 50 || cfg.InputPixelsPerInch > 600 {
		xos.ExitWithMsg("input pixels per inch must be in the range 50 to 600")
	}

	if cfg.OutputPixelsPerInch == 0 {
		cfg.OutputPixelsPerInch = cfg.InputPixelsPerInch
	} else if cfg.OutputPixelsPerInch < 50 || cfg.OutputPixelsPerInch > 600 {
		xos.ExitWithMsg("output pixels per inch must be either unset or in the range 50 to 600")
	}

	if cfg.Quality < 0 || cfg.Quality > 100 {
		xos.ExitWithMsg("quality must be in the range 0 to 100")
	}

	queue := xos.NewTaskQueue(&xos.TaskQueueConfig{})
	for _, one := range collectFilesToProcess(args) {
		queue.Submit(createTask(&cfg, one))
	}
	queue.Shutdown()
	xos.Exit(0)
}

func createTask(cfg *config, imgPath string) func() {
	return func() {
		remove, err := processImage(cfg, imgPath)
		if err != nil {
			slog.Error(errs.NewWithCause("unable to process "+imgPath, err).Error())
			return
		}
		if remove {
			if err = os.Remove(imgPath); err != nil {
				slog.Error(errs.NewWithCause("unable to remove "+imgPath, err).Error())
			}
		}
	}
}

func collectFilesToProcess(args []string) []string {
	all := make(map[string]bool)
	extToProcess := make(map[string]bool)
	for _, one := range []string{".png", ".webp", ".jpg", ".jpeg", ".gif", ".tif", ".tiff", ".bmp"} {
		extToProcess[one] = true
	}
	for _, one := range args {
		xos.ExitIfErr(filepath.Walk(one, func(path string, info fs.FileInfo, err error) error {
			if err != nil {
				return err
			}
			hidden := strings.HasPrefix(info.Name(), ".")
			if info.IsDir() {
				if hidden {
					return filepath.SkipDir
				}
				return nil
			}
			if hidden {
				return nil
			}
			if extToProcess[strings.ToLower(filepath.Ext(path))] {
				path, err = filepath.Abs(path)
				if err != nil {
					return errs.Wrap(err)
				}
				all[path] = true
			}
			return nil
		}))
	}
	sorted := make([]string, 0, len(all))
	for k := range all {
		sorted = append(sorted, k)
	}
	xstrings.SortStringsNaturalAscending(sorted)
	return sorted
}

func processImage(cfg *config, imgPath string) (bool, error) {
	img, err := loadImage(imgPath)
	if err != nil {
		return false, err
	}
	b := img.Bounds()
	w := b.Dx()
	h := b.Dy()
	blockWidth := 0
	blockHeight := 0
	if cfg.ForceSize != "" {
		if result := sizeRegex.FindStringSubmatchIndex(cfg.ForceSize); len(result) == 6 {
			if blockWidth, err = strconv.Atoi(cfg.ForceSize[result[2]:result[3]]); err != nil {
				blockWidth = 0
			}
			if blockHeight, err = strconv.Atoi(cfg.ForceSize[result[4]:result[5]]); err != nil {
				blockHeight = 0
			}
		}
	}
	newPath := imgPath[:len(imgPath)-len(filepath.Ext(imgPath))]
	if blockWidth <= 0 || blockHeight <= 0 {
		if w%cfg.InputPixelsPerInch != 0 || h%cfg.InputPixelsPerInch != 0 {
			if cfg.KeepGoing {
				return false, nil
			}
			return false, errs.Newf("image does not have a ppi of %d: %s", cfg.InputPixelsPerInch, imgPath)
		}
		if result := sizeRegex.FindStringSubmatchIndex(newPath); len(result) == 6 {
			var inlineW, inlineH int
			if inlineW, err = strconv.Atoi(newPath[result[2]:result[3]]); err != nil {
				inlineW = 0
			}
			if inlineH, err = strconv.Atoi(newPath[result[4]:result[5]]); err != nil {
				inlineH = 0
			}
			if inlineW > 0 && inlineH > 0 && (w != inlineW*cfg.InputPixelsPerInch || h != inlineH*cfg.InputPixelsPerInch) {
				if cfg.KeepGoing {
					return false, nil
				}
				return false, errs.New("image has wrong dimensions: " + imgPath)
			}
			newPath = xstrings.CollapseSpaces(newPath[:result[0]] + newPath[result[1]:])
		}
		if result := ppiRegex.FindStringSubmatchIndex(newPath); len(result) == 4 {
			var ppi int
			if ppi, err = strconv.Atoi(newPath[result[2]:result[3]]); err != nil {
				ppi = 0
			}
			if ppi != 0 && ppi != cfg.InputPixelsPerInch {
				if cfg.KeepGoing {
					return false, nil
				}
				return false, errs.New("image has wrong pixels-per-inch in name: " + imgPath)
			}
			newPath = xstrings.CollapseSpaces(newPath[:result[0]] + newPath[result[1]:])
		}
		if w > 16383 {
			rgba, ok := img.(*image.RGBA)
			if !ok {
				b = image.Rect(0, 0, w, h)
				rgba = image.NewRGBA(b)
				draw.Draw(rgba, b, img, b.Min, draw.Src)
			}
			half := image.Rect(0, 0, w/2, h)
			dst := image.NewRGBA(half)
			draw.Draw(dst, half, rgba, b.Min, draw.Src)
			if _, err = writeChunkAsPNG(newPath+" - Left.png", dst, cfg); err != nil {
				return false, err
			}
			draw.Draw(dst, half, rgba, image.Pt(w/2, 0), draw.Src)
			if _, err = writeChunkAsPNG(newPath+" - Right.png", dst, cfg); err != nil {
				return false, err
			}
			return true, nil
		}
		if h > 16383 {
			rgba, ok := img.(*image.RGBA)
			if !ok {
				b = image.Rect(0, 0, w, h)
				rgba = image.NewRGBA(b)
				draw.Draw(rgba, b, img, b.Min, draw.Src)
			}
			half := image.Rect(0, 0, w, h/2)
			dst := image.NewRGBA(half)
			draw.Draw(dst, half, rgba, b.Min, draw.Src)
			if _, err = writeChunkAsPNG(newPath+" - Top.png", dst, cfg); err != nil {
				return false, err
			}
			draw.Draw(dst, half, rgba, image.Pt(0, h/2), draw.Src)
			if _, err = writeChunkAsPNG(newPath+" - Bottom.png", dst, cfg); err != nil {
				return false, err
			}
			return true, nil
		}
		blockWidth = w / cfg.InputPixelsPerInch
		blockHeight = h / cfg.InputPixelsPerInch
	}
	newPath = fmt.Sprintf("%s %dx%d @%d ppi.webp", newPath, blockWidth, blockHeight, cfg.OutputPixelsPerInch)
	if imgPath != newPath || cfg.InputPixelsPerInch != cfg.OutputPixelsPerInch || cfg.ForceSize != "" {
		fmt.Println(filepath.Base(imgPath), "->", filepath.Base(newPath))
		needRemove := true
		if imgPath == newPath {
			needRemove = false
			newPath = newPath[:len(newPath)-5] + "_.webp"
		}
		args := make([]string, 0, 16)
		args = append(args, "-preset", "photo", "-q", strconv.Itoa(cfg.Quality), "-m", "6", "-mt", "-af", "-quiet")
		if cfg.InputPixelsPerInch != cfg.OutputPixelsPerInch || cfg.ForceSize != "" {
			args = append(args, "-resize", strconv.Itoa(blockWidth*cfg.OutputPixelsPerInch),
				strconv.Itoa(blockHeight*cfg.OutputPixelsPerInch))
		}
		args = append(args, "-o", newPath, imgPath)
		cmd := exec.Command(cwebp, args...)
		var out []byte
		out, err = cmd.CombinedOutput()
		if err != nil {
			return false, errs.NewWithCause("unable to process "+imgPath+"\n\n"+string(out), err)
		}
		str := strings.TrimSpace(string(out))
		if str != "" && str != "libpng warning: iCCP: known incorrect sRGB profile" {
			fmt.Println(str)
		}
		if !needRemove {
			xos.ExitIfErr(os.Remove(imgPath))
			xos.ExitIfErr(os.Rename(newPath, newPath[:len(newPath)-6]+".webp"))
		}
		return needRemove, nil
	}
	return false, nil
}

func loadImage(imgPath string) (image.Image, error) {
	f, err := os.Open(imgPath)
	if err != nil {
		return nil, errs.NewWithCause("unable to open image: "+imgPath, err)
	}
	defer xio.CloseIgnoringErrors(f)
	var img image.Image
	if img, _, err = image.Decode(f); err != nil {
		return nil, errs.NewWithCause("unable to decode image: "+imgPath, err)
	}
	return img, nil
}

func writeChunkAsPNG(filePath string, img image.Image, cfg *config) (bool, error) {
	f, err := os.Create(filePath)
	if err != nil {
		return false, errs.NewWithCause("unable to create "+filePath, err)
	}
	if err = png.Encode(f, img); err != nil {
		return false, errs.NewWithCause("unable to encode "+filePath, err)
	}
	if err = f.Close(); err != nil {
		return false, errs.NewWithCause("unable to encode "+filePath, err)
	}
	defer func() {
		xos.ExitIfErr(os.Remove(filePath))
	}()
	return processImage(cfg, filePath)
}
