package main

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// Sky's silks host (silks.skyracing.com.au) has a PNG for each runner entry at /silks/JC<SilkColor>.png, where SilkColor is the number the DigiAPI's
// /racerunners gives the runner (8 digits; null for a greyhound). The real pictures are 77 x 50, a jacket and a cap side by side; these are stand-ins of the
// same size, a jacket and a cap in two colours made from the number, so the same number is always the same picture.
var silkFile = regexp.MustCompile(`^/silks/JC\d{1,12}\.png$`)

// silkColor is a thoroughbred or harness runner's SilkColor: a number of 8 digits, the same for the same runner whenever it is asked. Nil for a greyhound.
func silkColor(m digiMeeting, r tabRace, ru tabRunner) any {
	if m.Racing == "G" {
		return nil
	}
	h := fnv.New32a()
	h.Write([]byte(strings.Join([]string{m.Date, m.Venue, strconv.Itoa(r.Number), strconv.Itoa(ru.Number)}, "|")))
	return fmt.Sprintf("%08d", 52000000+int(h.Sum32()%1000000))
}

func serveSilk(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/silks/JC"), ".png"))
	if n == 0 {
		http.NotFound(w, r)
		return
	}
	body := silkPNG(uint32(n))
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

func silkPNG(n uint32) []byte {
	jacket := color.RGBA{uint8(n * 37), uint8(n * 91 >> 3), uint8(n * 17 >> 5), 255}
	cap := color.RGBA{uint8(n * 53 >> 2), uint8(n * 29), uint8(n * 71 >> 4), 255}
	img := image.NewRGBA(image.Rect(0, 0, 77, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 77; x++ {
			switch {
			case x >= 1 && x < 44 && y >= 2: // the jacket, with its collar at the top, as in the real pictures
				img.Set(x, y, jacket)
			case x >= 57 && x < 76 && y >= 16 && y < 32: // the cap, small and to the right
				img.Set(x, y, cap)
			}
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}
