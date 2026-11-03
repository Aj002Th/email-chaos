package config

import "testing"

func TestExampleConfigLoads(t *testing.T) {
	got, err := Load("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if got.ListenAddr != "0.0.0.0:1143" || got.Global.NewMail.Rate != 1 {
		t.Fatalf("%+v", got)
	}
}
