package scene

import (
	"bytes"
	"encoding/json"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"
)

var noon = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func TestEveryBuiltinSceneIsValidAndHasAThumb(t *testing.T) {
	for _, id := range BuiltinIDs {
		spec := Builtin(id, noon)
		if spec == nil {
			t.Fatalf("%s is missing", id)
		}
		if err := spec.Validate(); err != nil {
			t.Errorf("%s: %v", id, err)
		}
		thumb := Thumb(spec)
		if raw, _ := json.Marshal(thumb); len(thumb) < 5 || len(raw) > 24*1024 {
			t.Errorf("%s: thumb has %d inks, %d bytes", id, len(thumb), len(raw))
		}
		if dir := os.Getenv("SCENE_THUMB_OUT"); dir != "" {
			raw, _ := json.Marshal(thumb)
			_ = os.WriteFile(dir+"/"+id+".json", raw, 0o644)
		}
	}
	if Builtin("nope", noon) != nil {
		t.Error("an unknown id returned a scene")
	}
}

func TestSeasonBoundaries(t *testing.T) {
	for day, want := range map[string]string{
		"2026-12-17": "", "2026-12-18": "winter", "2026-12-30": "winter", "2026-12-31": "newyear", "2027-01-03": "newyear", "2027-01-04": "",
		"2027-02-04": "", "2027-02-05": "spring", "2027-02-12": "spring", "2027-02-13": "", "2029-02-12": "spring", "2050-01-22": "spring", "2051-02-11": "",
	} {
		for _, zone := range []*time.Location{time.UTC, time.FixedZone("east", 8*3600), time.FixedZone("west", -8*3600)} {
			for _, clock := range []string{"00:00", "23:59"} {
				at, err := time.ParseInLocation("2006-01-02 15:04", day+" "+clock, zone)
				if err != nil {
					t.Fatal(err)
				}
				if got := Today(at); got != want {
					t.Errorf("%s %s %s = %q, want %q", day, clock, zone, got, want)
				}
			}
		}
	}
}

func TestNextFindsTheComingFestival(t *testing.T) {
	for day, want := range map[string]string{"2026-12-18": "winter", "2027-01-04": "spring", "2027-02-13": "winter", "2051-02-11": "winter"} {
		at, _ := time.Parse(time.DateOnly, day)
		if got := Next(at); got != want {
			t.Errorf("%s = %q, want %q", day, got, want)
		}
	}
}

func TestNewYearSignShowsTheComingYear(t *testing.T) {
	sign := func(at time.Time) string {
		layers := Builtin("newyear", at).Layers
		return strings.ReplaceAll(strings.Join(layers[len(layers)-1].Sprites, ""), "digit-", "")
	}
	if a, b := sign(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)), sign(noon); a != "2027" || b != "2027" {
		t.Fatalf("New Year's Eve shows %s, New Year's Day shows %s", a, b)
	}
}

func TestParseAcceptsFencedFilesAndExplainsMistakes(t *testing.T) {
	spec, _ := json.Marshal(Builtin("camp", noon))
	good := "```json\n{\"name\": \" 我的露营 \", \"backdrop\": " + string(spec) + "}\n```"
	s, err := Parse(good)
	if err != nil || s.Name != "我的露营" || len(s.Backdrop.Sprites) == 0 {
		t.Fatalf("Parse = %+v, %v", s.Name, err)
	}
	if !LooksLikeScene(good) || LooksLikeScene(`{"name":"x","base":"dark","backdrop":{"from":"#111111","to":"#222222"}}`) {
		t.Error("scene and skin files are not told apart")
	}
	for name, in := range map[string]string{
		"no name":       `{"backdrop": ` + string(spec) + `}`,
		"no backdrop":   `{"name": "x"}`,
		"unknown field": `{"name": "x", "extra": 1, "backdrop": ` + string(spec) + `}`,
		"bad ink":       strings.Replace(good, `"motion"`, `"motions"`, 1),
		"too big":       `{"name": "` + strings.Repeat("x", MaxFileBytes) + `"}`,
	} {
		if _, err := Parse(in); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestPreviewShowsBothThemes(t *testing.T) {
	for _, id := range BuiltinIDs {
		raw, err := Preview(Builtin(id, noon))
		if err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if b := img.Bounds(); b.Dx() != previewW || b.Dy() != previewH || img.At(2, 200) == img.At(2, previewH-200) {
			t.Errorf("%s: preview is %v, or both halves look the same", id, b)
		}
		if dir := os.Getenv("SCENE_THUMB_OUT"); dir != "" {
			_ = os.WriteFile(dir+"/"+id+"-preview.png", raw, 0o644)
		}
	}
}
