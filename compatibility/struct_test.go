package compatibility

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PeterZerlauth/beckhoff/ads"
	"github.com/PeterZerlauth/beckhoff/client"
	"github.com/PeterZerlauth/beckhoff/logger"
	"github.com/PeterZerlauth/beckhoff/router"
	"github.com/PeterZerlauth/beckhoff/server"
	"github.com/PeterZerlauth/beckhoff/symbol"
)

// Ports of the typed-struct scenario: never run concurrently with another
// suite (the compatibility suite already forbids that for its other ports).
const (
	structRouterPort = 48995
	structGoSrvPort  = 25102
)

// pointGo is the Go-side shape of ST_POINT { X : REAL; Y : REAL }.
type pointGo struct {
	X float32
	Y float32
}

func float32Hex(f float32) string {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], math.Float32bits(f))
	return hex.EncodeToString(b[:])
}

// hexFloats parses a hex string of 4-byte little-endian groups into floats.
func hexFloats(t *testing.T, hexStr string) []float32 {
	t.Helper()
	raw, err := hex.DecodeString(hexStr)
	if err != nil {
		t.Fatalf("decode hex %q: %v", hexStr, err)
	}
	if len(raw)%4 != 0 {
		t.Fatalf("hex %q is not a multiple of 4 bytes", hexStr)
	}
	out := make([]float32, 0, len(raw)/4)
	for i := 0; i+4 <= len(raw); i += 4 {
		out = append(out, math.Float32frombits(binary.LittleEndian.Uint32(raw[i:])))
	}
	return out
}

// runStruct drives one harness invocation and returns its trimmed output.
func runStruct(t *testing.T, dotnet, dll string, env []string, args ...string) string {
	t.Helper()
	c := exec.Command(dotnet, append([]string{dll}, args...)...)
	c.Env = env
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("harness %v: %v (output: %s)", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestStructTypeInterop proves the typed wire layout against the official
// C# stack: struct, array and enum symbols live at raw index-group
// addresses served by the Go server's OnRead/OnWrite; the official stack
// writes bytes there and the Go typed reader decodes them, and the Go
// typed writer encodes them and the official stack reads the bytes back.
// The comparison is byte-exact (hex), with the official stack's own
// little-endian float parse as a cross-check.
func TestStructTypeInterop(t *testing.T) {
	dotnet := findDotnet()
	if dotnet == "" {
		t.Skip("no .NET SDK found (looked in PATH and ~/.dotnet); interop tests need one")
	}
	harnessDll := buildHarness(t, dotnet)

	// The router reads settings.json from the working directory.
	work := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })
	cfg := fmt.Sprintf(`{
  "AmsRouter": {
    "Name": "StructInteropRouter",
    "NetId": %q,
    "TcpPort": %d,
    "RemoteConnections": []
  }
}`, testNetId, structRouterPort)
	if err := os.WriteFile(filepath.Join(work, "settings.json"), []byte(cfg), 0o666); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	if err := os.Chdir(work); err != nil {
		t.Fatalf("chdir: %v", err)
	}

	logger.GetLogger(t.TempDir(), 7)

	r := router.NewRouter()
	if err := r.Start(); err != nil {
		t.Fatalf("router start: %v", err)
	}
	t.Cleanup(r.Stop)

	// Go server: one raw buffer, served through OnRead/OnWrite at the
	// symbols' index-group addresses; the symbol table provides the typed
	// metadata (name, size, type) the client resolves.
	goSrv := server.NewSymbolicServer(structGoSrvPort, "StructServer")
	var buf [512]byte // only touched from callbacks, which the server serialises
	goSrv.Server.OnRead = func(g, o uint32, out []byte) ads.ErrorCode {
		if g == 1 && int(o)+len(out) <= len(buf) {
			copy(out, buf[o:])
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}
	goSrv.Server.OnWrite = func(g, o uint32, data []byte) ads.ErrorCode {
		if g == 1 && int(o)+len(data) <= len(buf) {
			copy(buf[o:], data)
			return ads.NoError
		}
		return ads.DeviceSymbolNotFound
	}

	goSrv.AddDataType(&symbol.DataTypeEntry{
		EntryName: "ST_POINT", TypeName: "ST_POINT", BaseTypeID: ads.DtBigType,
		Size: 8, Flags: symbol.DataTypeFlagDataType,
		SubItems: []*symbol.DataTypeEntry{
			{EntryName: "X", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 0},
			{EntryName: "Y", TypeName: "REAL", BaseTypeID: ads.DtReal32, Size: 4, Offset: 4},
		},
	})
	goSrv.AddDataType(&symbol.DataTypeEntry{
		EntryName: "ARRAY[0..2] OF REAL", TypeName: "REAL", BaseTypeID: ads.DtReal32,
		Size: 12, Flags: symbol.DataTypeFlagDataType,
		ArrayDim:   1,
		ArrayInfos: []symbol.ArrayInfo{{LowerBound: 0, Elements: 3}},
	})
	goSrv.AddDataType(&symbol.DataTypeEntry{
		EntryName: "E_LEVEL", TypeName: "INT", BaseTypeID: ads.DtInt16,
		Size: 2, Flags: symbol.DataTypeFlagDataType | symbol.DataTypeFlagEnumInfos,
		Enums: []symbol.EnumInfo{
			{Name: "Off", Value: []byte{0, 0}},
			{Name: "On", Value: []byte{1, 0}},
		},
	})

	goSrv.AddSymbol(server.Symbol{
		Name: "MAIN.point", IndexGroup: 1, IndexOffset: 100,
		Size: 8, DataType: ads.DtBigType, Type: "ST_POINT",
	})
	goSrv.AddSymbol(server.Symbol{
		Name: "MAIN.points", IndexGroup: 1, IndexOffset: 200,
		Size: 12, DataType: ads.DtBigType, Type: "ARRAY[0..2] OF REAL",
	})
	goSrv.AddSymbol(server.Symbol{
		Name: "MAIN.level", IndexGroup: 1, IndexOffset: 300,
		Size: 2, DataType: ads.DtInt16, Type: "E_LEVEL",
	})
	goSrv.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", structRouterPort))
	if err := goSrv.Start(); err != nil {
		t.Fatalf("go server start: %v", err)
	}
	t.Cleanup(goSrv.Stop)

	env := append(os.Environ(),
		"AmsRouter__LoopbackIP=127.0.0.1",
		fmt.Sprintf("AmsRouter__LoopbackPort=%d", structRouterPort),
	)
	if root := filepath.Dir(dotnet); os.Getenv("DOTNET_ROOT") == "" {
		env = append(env, "DOTNET_ROOT="+root)
	}

	gc := client.NewClient()
	gc.SetTimeout(5 * time.Second)
	gc.SetRouterAddress(fmt.Sprintf("127.0.0.1:%d", structRouterPort))
	if err := gc.Connect(testNetId, structGoSrvPort); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = gc.Close() })

	// The typed codec resolves ST_POINT / ARRAY / E_LEVEL through the
	// uploaded data type table.
	if _, err := gc.UploadDataTypes(); err != nil {
		t.Fatalf("UploadDataTypes: %v", err)
	}

	// --- Struct: official write -> Go typed read --------------------------
	out := runStruct(t, dotnet, harnessDll, env, "struct", "write",
		testNetId, fmt.Sprint(structGoSrvPort), "1", "100",
		float32Hex(1.5)+float32Hex(-2.5))
	if out != "STRUCTWROTE 0" {
		t.Fatalf("official struct write: %q", out)
	}
	p, err := client.ReadValueByNameAs[pointGo](gc, "MAIN.point")
	if err != nil {
		t.Fatalf("ReadValueByNameAs: %v", err)
	}
	if p.X != 1.5 || p.Y != -2.5 {
		t.Errorf("official-written struct = %+v, want {1.5 -2.5}", p)
	}

	// --- Struct: Go typed write -> official raw read -----------------------
	if err := gc.WriteValueByName("MAIN.point", pointGo{X: 3.25, Y: -4.75}); err != nil {
		t.Fatalf("WriteValueByName: %v", err)
	}
	out = runStruct(t, dotnet, harnessDll, env, "struct", "read",
		testNetId, fmt.Sprint(structGoSrvPort), "1", "100", "8")
	fields := strings.Fields(out)
	if len(fields) < 4 || fields[0] != "STRUCTREAD" || fields[1] != "0" {
		t.Fatalf("official struct read: %q", out)
	}
	if got := hexFloats(t, fields[2]); len(got) != 2 || got[0] != 3.25 || got[1] != -4.75 {
		t.Errorf("official-read struct = %v (hex %s), want [3.25 -4.75]", got, fields[2])
	}
	// The official stack's own float interpretation must agree.
	if fields[3] != "3.25" || fields[4] != "-4.75" {
		t.Errorf("official float parse = %v, want 3.25 -4.75", fields[3:])
	}

	// --- Array: official write -> Go typed read ----------------------------
	out = runStruct(t, dotnet, harnessDll, env, "struct", "write",
		testNetId, fmt.Sprint(structGoSrvPort), "1", "200",
		float32Hex(0.5)+float32Hex(1.5)+float32Hex(2.5))
	if out != "STRUCTWROTE 0" {
		t.Fatalf("official array write: %q", out)
	}
	v, err := gc.ReadValueByName("MAIN.points")
	if err != nil {
		t.Fatalf("ReadValueByName: %v", err)
	}
	arr, ok := v.([]any)
	if !ok || len(arr) != 3 {
		t.Fatalf("ReadValue = %T (len %d), want []any of 3", v, len(arr))
	}
	for i, want := range []float32{0.5, 1.5, 2.5} {
		if arr[i] != want {
			t.Errorf("array[%d] = %#v, want %#v", i, arr[i], want)
		}
	}

	// --- Array: Go typed write -> official raw read ------------------------
	if err := gc.WriteValueByName("MAIN.points",
		[]any{float32(9.5), float32(10.5), float32(11.5)}); err != nil {
		t.Fatalf("WriteValueByName: %v", err)
	}
	out = runStruct(t, dotnet, harnessDll, env, "struct", "read",
		testNetId, fmt.Sprint(structGoSrvPort), "1", "200", "12")
	fields = strings.Fields(out)
	if len(fields) < 4 || fields[0] != "STRUCTREAD" || fields[1] != "0" {
		t.Fatalf("official array read: %q", out)
	}
	if got := hexFloats(t, fields[2]); len(got) != 3 ||
		got[0] != 9.5 || got[1] != 10.5 || got[2] != 11.5 {
		t.Errorf("official-read array = %v (hex %s), want [9.5 10.5 11.5]", got, fields[2])
	}

	// --- Enum: official write -> Go typed read -----------------------------
	out = runStruct(t, dotnet, harnessDll, env, "struct", "write",
		testNetId, fmt.Sprint(structGoSrvPort), "1", "300", "0700")
	if out != "STRUCTWROTE 0" {
		t.Fatalf("official enum write: %q", out)
	}
	v, err = gc.ReadValueByName("MAIN.level")
	if err != nil {
		t.Fatalf("ReadValueByName: %v", err)
	}
	if v != int16(7) {
		t.Errorf("official-written enum = %#v, want int16(7)", v)
	}

	// --- Enum: Go typed write (by enumerator name) -> official raw read ----
	if err := gc.WriteValueByName("MAIN.level", "On"); err != nil {
		t.Fatalf("WriteValueByName: %v", err)
	}
	out = runStruct(t, dotnet, harnessDll, env, "struct", "read",
		testNetId, fmt.Sprint(structGoSrvPort), "1", "300", "2")
	fields = strings.Fields(out)
	if len(fields) < 3 || fields[0] != "STRUCTREAD" || fields[1] != "0" {
		t.Fatalf("official enum read: %q", out)
	}
	if fields[2] != "0100" {
		t.Errorf("official-read enum = %s, want 0100 (On)", fields[2])
	}
}
