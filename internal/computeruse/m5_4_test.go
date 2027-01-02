package computeruse

import "testing"

func TestParseDarwinDisplaysJSONMultiMonitor(t *testing.T) {
	raw := []byte(`[{"x":0,"y":0,"w":1440,"h":900,"primary":true},{"x":1440,"y":-200,"w":1920,"h":1080,"primary":false}]`)
	displays, err := parseDarwinDisplaysJSON(raw, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(displays) != 2 {
		t.Fatalf("displays = %+v, want 2", displays)
	}
	if displays[0].Name != "primary" || !displays[0].Primary || displays[0].Width != 2880 || displays[0].Height != 1800 {
		t.Fatalf("display 0 = %+v", displays[0])
	}
	if displays[1].Primary || displays[1].X != 2880 || displays[1].Y != -400 || displays[1].Width != 3840 || displays[1].Height != 2160 {
		t.Fatalf("display 1 = %+v", displays[1])
	}
	if _, err := parseDarwinDisplaysJSON([]byte("not-json"), 1); err == nil {
		t.Fatal("invalid JSON should error")
	}
	if _, err := parseDarwinDisplaysJSON([]byte("[]"), 1); err == nil {
		t.Fatal("empty display list should error")
	}
}

func TestParseDarwinDisplaysJSONPerDisplayScale(t *testing.T) {
	raw := []byte(`[{"x":0,"y":0,"w":1440,"h":900,"scale":2,"primary":true},{"x":1440,"y":0,"w":1920,"h":1080,"scale":1,"primary":false}]`)
	displays, err := parseDarwinDisplaysJSON(raw, 1)
	if err != nil {
		t.Fatal(err)
	}
	if displays[0].Width != 2880 || displays[0].Height != 1800 {
		t.Fatalf("primary display should use its own scale 2: %+v", displays[0])
	}
	if displays[1].Width != 1920 || displays[1].Height != 1080 || displays[1].X != 1440 {
		t.Fatalf("secondary display should use its own scale 1: %+v", displays[1])
	}
}
