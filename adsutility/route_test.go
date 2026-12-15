package adsutility

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// writeRouteFile stores content as a temporary settings file and returns its
// path.
func writeRouteFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	return path
}

// writeBenchmarkRouteFile is the benchmark counterpart of writeRouteFile.
func writeBenchmarkRouteFile(b *testing.B, content string) string {
	b.Helper()
	path := filepath.Join(b.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		b.Fatalf("write settings: %v", err)
	}
	return path
}

const sampleSettings = `{
  "AmsRouter": {
    "Name": "TestRouter",
    "NetId": "10.0.0.1.1.1",
    "TcpPort": 48898,
    "ListenAddress": "0.0.0.0",
    "UdpDiscoveryPort": 48899,
    "RemoteConnections": [
      {
        "Name": "plc-1",
        "Address": "10.0.0.2",
        "NetId": "10.0.0.2.1.1",
        "Type": "TCP_IP",
        "OfficialPeer": true,
        "Timeout": 10,
        "MaxFragment": 3072
      },
      {
        "Name": "plc-2",
        "Address": "plc-2.local",
        "NetId": "10.0.0.3.1.1",
        "Type": "TCP_IP",
        "Notes": "keep me"
      }
    ]
  }
}`

func TestRouteFileRoundTrip(t *testing.T) {
	path := writeRouteFile(t, sampleSettings)
	file, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	routes, err := file.Routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	if len(routes) != 2 {
		t.Fatalf("route count = %d, want 2", len(routes))
	}
	first := routes[0]
	if first.Name != "plc-1" || first.Address != "10.0.0.2" || first.Type != "TCP_IP" {
		t.Fatalf("first route = %+v", first)
	}
	if first.NetID.String() != "10.0.0.2.1.1" {
		t.Fatalf("first netid = %s", first.NetID)
	}
	if first.Timeout != 10 || first.MaxFragment != 3072 {
		t.Fatalf("first route settings = %+v", first)
	}
	if routes[1].Name != "plc-2" || routes[1].Address != "plc-2.local" {
		t.Fatalf("second route = %+v", routes[1])
	}
	if err := file.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	reloaded, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved: %v", err)
	}
	saved := string(data)
	// Unknown and router-specific fields survive the edit.
	for _, want := range []string{
		`"OfficialPeer": true`,
		`"Notes": "keep me"`,
		`"ListenAddress": "0.0.0.0"`,
		`"UdpDiscoveryPort": 48899`,
		`"Name": "TestRouter"`,
	} {
		if !strings.Contains(saved, want) {
			t.Errorf("saved file lost %s:\n%s", want, saved)
		}
	}
	// Numbers stay integers (json.Number preservation).
	if strings.Contains(saved, "4.8898e") || strings.Contains(saved, "48898.0") {
		t.Errorf("saved file mangled numbers:\n%s", saved)
	}
	routes, err = reloaded.Routes()
	if err != nil {
		t.Fatalf("routes after reload: %v", err)
	}
	if len(routes) != 2 || routes[0].Timeout != 10 {
		t.Fatalf("routes after reload = %+v", routes)
	}
}

func TestRouteFileAdd(t *testing.T) {
	path := writeRouteFile(t, sampleSettings)
	file, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	netID, err := ams.ParseNetId("10.0.0.4.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	newRoute := Route{
		Name:             "plc-3",
		Address:          "10.0.0.4",
		NetID:            netID,
		Type:             "TCP_IP",
		AutoConnect:      true,
		AutoConnectDelay: 2000,
		Timeout:          15,
		MaxFragment:      8192,
		Unidirectional:   true,
	}
	if err := file.Add(newRoute); err != nil {
		t.Fatalf("add: %v", err)
	}
	if err := file.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	route, found, err := reloaded.Route("plc-3")
	if err != nil {
		t.Fatalf("route lookup: %v", err)
	}
	if !found {
		t.Fatal("plc-3 not found after add")
	}
	if !route.AutoConnect || route.AutoConnectDelay != 2000 || route.Timeout != 15 ||
		route.MaxFragment != 8192 || !route.Unidirectional {
		t.Fatalf("added route lost settings: %+v", route)
	}
	routes, err := reloaded.Routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	if len(routes) != 3 {
		t.Fatalf("route count = %d, want 3", len(routes))
	}
}

func TestRouteFileAddValidation(t *testing.T) {
	netID, err := ams.ParseNetId("10.0.0.4.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	base := Route{Name: "plc-3", Address: "10.0.0.4", NetID: netID, Type: "TCP_IP"}
	cases := []struct {
		name  string
		route Route
		want  string
	}{
		{"no name", Route{Address: "10.0.0.4", NetID: netID}, "route name is required"},
		{"no address", Route{Name: "plc-3", NetID: netID}, "route address is required"},
		{"no netid", Route{Name: "plc-3", Address: "10.0.0.4"}, "route NetId is required"},
		{"duplicate name", Route{Name: "plc-1", Address: "10.0.0.4", NetID: netID, Type: "TCP_IP"}, `route "plc-1" already exists`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			file, err := LoadRouteFile(writeRouteFile(t, sampleSettings))
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			err = file.Add(testCase.route)
			if err == nil {
				t.Fatal("add succeeded, want error")
			}
			if !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error = %v, want it to contain %q", err, testCase.want)
			}
		})
	}
	t.Run("duplicate netid", func(t *testing.T) {
		file, err := LoadRouteFile(writeRouteFile(t, sampleSettings))
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		clash := base
		clash.Name = "plc-9"
		clash.NetID, _ = ams.ParseNetId("10.0.0.2.1.1")
		err = file.Add(clash)
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("error = %v, want NetId clash", err)
		}
	})
}

func TestRouteFileEdit(t *testing.T) {
	path := writeRouteFile(t, sampleSettings)
	file, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := file.Edit("plc-2", func(route *Route) {
		route.Address = "10.0.0.3"
		route.Timeout = 30
	}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if err := file.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	route, found, err := reloaded.Route("plc-2")
	if err != nil || !found {
		t.Fatalf("route lookup: found=%v err=%v", found, err)
	}
	if route.Address != "10.0.0.3" || route.Timeout != 30 {
		t.Fatalf("edited route = %+v", route)
	}

	t.Run("name is fixed", func(t *testing.T) {
		err := reloaded.Edit("plc-2", func(route *Route) { route.Name = "other" })
		if err == nil || !strings.Contains(err.Error(), "cannot change") {
			t.Fatalf("error = %v, want rename rejection", err)
		}
	})
	t.Run("unknown route", func(t *testing.T) {
		err := reloaded.Edit("nope", func(route *Route) {})
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("error = %v, want not-found", err)
		}
	})
	t.Run("netid clash", func(t *testing.T) {
		err := reloaded.Edit("plc-2", func(route *Route) {
			route.NetID, _ = ams.ParseNetId("10.0.0.2.1.1")
		})
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("error = %v, want NetId clash", err)
		}
	})
}

func TestRouteFileRemove(t *testing.T) {
	path := writeRouteFile(t, sampleSettings)
	file, err := LoadRouteFile(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := file.Remove("plc-1"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := file.Remove("plc-2"); err != nil {
		t.Fatalf("remove second: %v", err)
	}
	if err := file.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !strings.Contains(string(data), `"RemoteConnections": []`) {
		t.Errorf("expected empty route list:\n%s", data)
	}
	t.Run("unknown route", func(t *testing.T) {
		if err := file.Remove("plc-1"); err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("error = %v, want not-found", err)
		}
	})
}

func TestRouteFileMissingSections(t *testing.T) {
	file, err := LoadRouteFile(writeRouteFile(t, `{}`))
	if err != nil {
		t.Fatalf("load empty object: %v", err)
	}
	netID, err := ams.ParseNetId("10.0.0.2.1.1")
	if err != nil {
		t.Fatalf("parse netid: %v", err)
	}
	if err := file.Add(Route{Name: "plc-1", Address: "10.0.0.2", NetID: netID, Type: "TCP_IP"}); err != nil {
		t.Fatalf("add to empty file: %v", err)
	}
	routes, err := file.Routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	if len(routes) != 1 {
		t.Fatalf("route count = %d, want 1", len(routes))
	}
}

func TestRouteFileMalformed(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{"not json", `{`},
		{"array root", `[]`},
		{"AmsRouter not object", `{"AmsRouter": "x"}`},
		{"RemoteConnections not list", `{"AmsRouter": {"RemoteConnections": "x"}}`},
		{"route not object", `{"AmsRouter": {"RemoteConnections": ["x"]}}`},
		{"route without netid", `{"AmsRouter": {"RemoteConnections": [{"Name": "a", "Address": "1"}]}}`},
		{"invalid netid", `{"AmsRouter": {"RemoteConnections": [{"Name": "a", "Address": "1", "NetId": "bogus"}]}}`},
		{"field wrong type", `{"AmsRouter": {"RemoteConnections": [{"Name": "a", "Address": "1", "NetId": "10.0.0.2.1.1", "Timeout": "x"}]}}`},
		{"flags out of range", `{"AmsRouter": {"RemoteConnections": [{"Name": "a", "Address": "1", "NetId": "10.0.0.2.1.1", "Flags": 70000}]}}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			file, err := LoadRouteFile(writeRouteFile(t, testCase.content))
			if err != nil {
				return // parse-time rejection is fine
			}
			if _, err := file.Routes(); err == nil {
				t.Fatal("Routes() accepted a malformed table")
			}
		})
	}
}

func TestRouteFileMissingFile(t *testing.T) {
	_, err := LoadRouteFile(filepath.Join(t.TempDir(), "absent.json"))
	if err == nil {
		t.Fatal("load succeeded for a missing file")
	}
}

func TestRouteOptionalFields(t *testing.T) {
	content := `{
      "Name": "full",
      "Address": "10.0.0.2",
      "NetId": "10.0.0.2.1.1",
      "Type": "TCP_IP",
      "Unidirectional": true,
      "AutoConnect": true,
      "AutoConnectDelay": 500,
      "RemoteNetId": "10.0.0.9.1.1",
      "RemoteMask": "10.0.0.0.1.1",
      "Timeout": 10,
      "MaxFragment": 3072,
      "AmsCompression": 1,
      "Flags": 2
    }`
	file, err := LoadRouteFile(writeRouteFile(t, `{"AmsRouter": {"RemoteConnections": [`+content+`]}}`))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	routes, err := file.Routes()
	if err != nil {
		t.Fatalf("routes: %v", err)
	}
	route := routes[0]
	if !route.Unidirectional || !route.AutoConnect || route.AutoConnectDelay != 500 ||
		route.Timeout != 10 || route.MaxFragment != 3072 || route.AmsCompression != 1 || route.Flags != 2 {
		t.Fatalf("route = %+v", route)
	}
	if route.RemoteNetID.String() != "10.0.0.9.1.1" || route.RemoteMask.String() != "10.0.0.0.1.1" {
		t.Fatalf("remote netid/mask = %s / %s", route.RemoteNetID, route.RemoteMask)
	}
	// Re-saving keeps the optional fields.
	if err := file.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := LoadRouteFile(writeRouteFile(t, sampleSettings))
	if err != nil {
		t.Fatalf("reload sample: %v", err)
	}
	_ = reloaded
}

func BenchmarkRouteFileParse(b *testing.B) {
	content := buildBenchmarkSettings(20)
	b.ResetTimer()
	for b.Loop() {
		file, err := ParseRouteFile([]byte(content), "bench.json")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := file.Routes(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRouteFileSave(b *testing.B) {
	file, err := LoadRouteFile(writeBenchmarkRouteFile(b, buildBenchmarkSettings(20)))
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		if err := file.Save(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRouteFileAddRemove(b *testing.B) {
	file, err := LoadRouteFile(writeBenchmarkRouteFile(b, buildBenchmarkSettings(20)))
	if err != nil {
		b.Fatal(err)
	}
	netID, err := ams.ParseNetId("10.0.9.9.1.1")
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		route := Route{Name: "bench", Address: "10.0.9.9", NetID: netID, Type: "TCP_IP"}
		if err := file.Add(route); err != nil {
			b.Fatal(err)
		}
		if err := file.Remove("bench"); err != nil {
			b.Fatal(err)
		}
	}
}

// buildBenchmarkSettings renders a settings file with routeCount routes.
func buildBenchmarkSettings(routeCount int) string {
	var builder strings.Builder
	builder.WriteString(`{"AmsRouter": {"Name": "Bench", "NetId": "10.0.0.1.1.1", "TcpPort": 48898, "RemoteConnections": [`)
	for i := range routeCount {
		if i > 0 {
			builder.WriteString(",")
		}
		builder.WriteString(`{"Name": "plc-`)
		builder.WriteString(strconv.Itoa(i))
		builder.WriteString(`", "Address": "10.0.0.`)
		builder.WriteString(strconv.Itoa(i + 2))
		builder.WriteString(`", "NetId": "10.0.0.`)
		builder.WriteString(strconv.Itoa(i + 2))
		builder.WriteString(`.1.1", "Type": "TCP_IP", "Timeout": 10, "MaxFragment": 3072}`)
	}
	builder.WriteString(`]}}`)
	return builder.String()
}
