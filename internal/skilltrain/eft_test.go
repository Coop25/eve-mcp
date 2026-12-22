package skilltrain

import (
	"slices"
	"testing"
)

func parse(t *testing.T, text string) Fit {
	t.Helper()
	f, ok := ParseEFT(text)
	if !ok {
		t.Fatalf("not parsed: %q", text)
	}
	return f
}

func TestParseEFT_Basic(t *testing.T) {
	f := parse(t, "\n  [Guardian, Logi, v2]\r\nLarge Remote Armor Repairer II\r\n")
	if f.Ship != "Guardian" || f.Name != "Logi, v2" || !slices.Equal(f.Items, []FitItem{{"Large Remote Armor Repairer II", 1}}) {
		t.Errorf("got %+v", f)
	}
}

func TestParseEFT_EmptySlotsOfflineChargesQty(t *testing.T) {
	f := parse(t, `[Cerberus, X]

[Empty Med slot]
[empty high slot]
Damage Control II /OFFLINE
Heavy Missile Launcher II, Scourge Fury Heavy Missile
Rapid Light Missile Launcher II, Scourge Fury Light Missile /offline

Hammerhead II x5
Nanite Repair Paste x100
`)
	want := []FitItem{{"Damage Control II", 1}, {"Heavy Missile Launcher II", 1}, {"Scourge Fury Heavy Missile", 1},
		{"Rapid Light Missile Launcher II", 1}, {"Scourge Fury Light Missile", 1}, {"Hammerhead II", 5}, {"Nanite Repair Paste", 100}}
	if !slices.Equal(f.Items, want) {
		t.Errorf("got  %+v\nwant %+v", f.Items, want)
	}
}

func TestParseEFT_MutatedModules(t *testing.T) {
	f := parse(t, `[Guardian, X]
50MN Abyssal Microwarpdrive [1]

[1] 50MN Abyssal Microwarpdrive
  50MN Microwarpdrive II
  Unstable 50MN Microwarpdrive Mutaplasmid
  cpu 50.1, power 150
`)
	if !slices.Equal(f.Items, []FitItem{{"50MN Abyssal Microwarpdrive", 1}}) {
		t.Errorf("got %+v", f.Items)
	}
}

func TestParseEFT_NotAFit(t *testing.T) {
	for _, s := range []string{"Guardian", "", "\n\n", "[Guardian]", "[, X]", "Damage Control II\n[Guardian, X]"} {
		if f, ok := ParseEFT(s); ok {
			t.Errorf("%q parsed as %+v", s, f)
		}
	}
}
