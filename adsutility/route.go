package adsutility

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/PeterZerlauth/beckhoff/ams"
)

// DefaultRouteFile is the settings file the router reads on start; AdsUtil
// edits the same file (both routers share the schema).
const DefaultRouteFile = "settings.json"

// Route is one entry of the router's remote-connection table, following the
// official TwinCAT.Ads.TcpRouter RouteConfig schema (the
// AmsRouter:RemoteConnections:[Index] keys). The Go router reads Name,
// Address, NetId, Type and Tls; the official router reads the full schema.
// Fields both routers ignore survive edits: the file is carried as a
// generic JSON tree and only the route entries are typed.
type Route struct {
	// Name identifies the route inside the table; unique per file.
	Name string
	// Address is the target's host name or IP address.
	Address string
	// NetID is the target's AMS NetId; unique per file.
	NetID ams.NetId
	// Type is the transport type; TCP_IP is the only transport this stack
	// implements. The official router keeps the field for dialog parity.
	Type string
	// Unidirectional marks directed routes: ADS requests from the peer are
	// not created (official field).
	Unidirectional bool
	// AutoConnect dials the route when the router starts.
	AutoConnect bool
	// AutoConnectDelay is the milliseconds to wait after a lost connection
	// before reconnecting (official default 2000).
	AutoConnectDelay int
	// RemoteNetID and RemoteMask select the reachable NetId range of the
	// route; zero when unset (official sub-route fields).
	RemoteNetID ams.NetId
	RemoteMask  ams.NetId
	// Timeout is the route connection timeout in seconds; zero when unset.
	Timeout int
	// MaxFragment is the route's maximum fragment size in bytes.
	MaxFragment int
	// AmsCompression is the route's AMS compression setting.
	AmsCompression int
	// Flags carries the route's official flag word.
	Flags uint16
}

// RouteFile is the router settings file, edited in place.
type RouteFile struct {
	path string
	root map[string]any
}

// LoadRouteFile reads the settings file at path. The file must exist and
// hold a JSON object; the AmsRouter section and its RemoteConnections list
// are created on demand when missing.
func LoadRouteFile(path string) (*RouteFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseRouteFile(data, path)
}

// ParseRouteFile parses settings-file bytes. Numbers are carried as
// json.Number so re-marshalling preserves the original formatting
// (integers stay integers).
func ParseRouteFile(data []byte, path string) (*RouteFile, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if root == nil {
		root = map[string]any{}
	}
	if _, err := objectSection(root, "AmsRouter"); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &RouteFile{path: path, root: root}, nil
}

// Path is the settings-file path.
func (f *RouteFile) Path() string { return f.path }

// Routes returns the route table in file order.
func (f *RouteFile) Routes() ([]Route, error) {
	_, list, err := f.routeTable()
	if err != nil {
		return nil, err
	}
	routes := make([]Route, 0, len(list))
	for i, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("route %d is not an object", i)
		}
		route, err := routeFromMap(entry)
		if err != nil {
			return nil, fmt.Errorf("route %d: %w", i, err)
		}
		routes = append(routes, route)
	}
	return routes, nil
}

// Route finds a route by name.
func (f *RouteFile) Route(name string) (Route, bool, error) {
	routes, err := f.Routes()
	if err != nil {
		return Route{}, false, err
	}
	for _, route := range routes {
		if route.Name == name {
			return route, true, nil
		}
	}
	return Route{}, false, nil
}

// Add appends a route. Name, Address and NetID are required; name and NetID
// must be unique inside the table.
func (f *RouteFile) Add(route Route) error {
	if err := validateRoute(route); err != nil {
		return err
	}
	routes, err := f.Routes()
	if err != nil {
		return err
	}
	for _, existing := range routes {
		if existing.Name == route.Name {
			return fmt.Errorf("route %q already exists", route.Name)
		}
		if existing.NetID == route.NetID {
			return fmt.Errorf("route for NetId %s already exists (%q)", route.NetID, existing.Name)
		}
	}
	section, list, err := f.routeTable()
	if err != nil {
		return err
	}
	section["RemoteConnections"] = append(list, routeToMap(route))
	return nil
}

// Edit applies mutate to the named route and replaces the entry. The route
// name is fixed; the mutate callback may change any other field, subject to
// the same validation as Add.
func (f *RouteFile) Edit(name string, mutate func(*Route)) error {
	routes, err := f.Routes()
	if err != nil {
		return err
	}
	index := -1
	for i, existing := range routes {
		if existing.Name == name {
			index = i
			break
		}
	}
	if index < 0 {
		return fmt.Errorf("route %q not found", name)
	}
	edited := routes[index]
	mutate(&edited)
	if edited.Name != name {
		return fmt.Errorf("route names cannot change (%q)", name)
	}
	if err := validateRoute(edited); err != nil {
		return err
	}
	for _, other := range routes {
		if other.Name == name {
			continue
		}
		if other.Name == edited.Name {
			return fmt.Errorf("route %q already exists", edited.Name)
		}
		if other.NetID == edited.NetID {
			return fmt.Errorf("route for NetId %s already exists (%q)", edited.NetID, other.Name)
		}
	}
	section, list, err := f.routeTable()
	if err != nil {
		return err
	}
	list[index] = routeToMap(edited)
	section["RemoteConnections"] = list
	return nil
}

// Remove deletes the named route.
func (f *RouteFile) Remove(name string) error {
	section, list, err := f.routeTable()
	if err != nil {
		return err
	}
	for i, item := range list {
		entry, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("route %d is not an object", i)
		}
		if routeName(entry) == name {
			remaining := append([]any{}, list[:i]...)
			remaining = append(remaining, list[i+1:]...)
			section["RemoteConnections"] = remaining
			return nil
		}
	}
	return fmt.Errorf("route %q not found", name)
}

// Save writes the file back: two-space indented JSON with a trailing newline,
// written atomically (temp file + rename). Map marshalling sorts keys
// alphabetically, so the first save may reorder the JSON keys — the content
// is unchanged.
func (f *RouteFile) Save() error {
	data, err := json.MarshalIndent(f.root, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temp := f.path + ".tmp"
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(temp, f.path)
}

// routeTable returns the AmsRouter section and the live RemoteConnections
// list (the caller must write the result back after mutating the slice).
func (f *RouteFile) routeTable() (map[string]any, []any, error) {
	section, err := f.amsRouterSection()
	if err != nil {
		return nil, nil, err
	}
	value, ok := section["RemoteConnections"]
	if !ok || value == nil {
		return section, nil, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, nil, errors.New("RemoteConnections is not a list")
	}
	return section, list, nil
}

// amsRouterSection returns the AmsRouter object, creating it when missing.
func (f *RouteFile) amsRouterSection() (map[string]any, error) {
	section, err := objectSection(f.root, "AmsRouter")
	if err != nil {
		return nil, err
	}
	f.root["AmsRouter"] = section
	return section, nil
}

// objectSection returns a JSON object under key, creating it when missing or
// null.
func objectSection(root map[string]any, key string) (map[string]any, error) {
	value, ok := root[key]
	if !ok || value == nil {
		return map[string]any{}, nil
	}
	section, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("field %q is not an object", key)
	}
	return section, nil
}

// validateRoute enforces the required route fields.
func validateRoute(route Route) error {
	if route.Name == "" {
		return errors.New("route name is required")
	}
	if route.Address == "" {
		return errors.New("route address is required")
	}
	if route.NetID == (ams.NetId{}) {
		return errors.New("route NetId is required")
	}
	return nil
}

// routeFromMap converts a JSON route entry; Name, Address and NetId are
// required, the remaining official fields are optional.
func routeFromMap(entry map[string]any) (Route, error) {
	var route Route
	var err error
	if route.Name, err = stringField(entry, "Name"); err != nil {
		return route, err
	}
	if route.Address, err = stringField(entry, "Address"); err != nil {
		return route, err
	}
	if route.Type, err = stringField(entry, "Type"); err != nil {
		return route, err
	}
	netIdString, _ := entry["NetId"].(string)
	route.NetID, err = ams.ParseNetId(netIdString)
	if err != nil {
		return route, fmt.Errorf("NetId: %w", err)
	}
	if route.Unidirectional, err = boolField(entry, "Unidirectional"); err != nil {
		return route, err
	}
	if route.AutoConnect, err = boolField(entry, "AutoConnect"); err != nil {
		return route, err
	}
	if route.AutoConnectDelay, err = intField(entry, "AutoConnectDelay"); err != nil {
		return route, err
	}
	if route.Timeout, err = intField(entry, "Timeout"); err != nil {
		return route, err
	}
	if route.MaxFragment, err = intField(entry, "MaxFragment"); err != nil {
		return route, err
	}
	if route.AmsCompression, err = intField(entry, "AmsCompression"); err != nil {
		return route, err
	}
	flags, err := intField(entry, "Flags")
	if err != nil {
		return route, err
	}
	if flags < 0 || flags > 0xffff {
		return route, fmt.Errorf("Flags %d out of range", flags)
	}
	route.Flags = uint16(flags)
	if remote, ok := entry["RemoteNetId"].(string); ok && remote != "" {
		if route.RemoteNetID, err = ams.ParseNetId(remote); err != nil {
			return route, fmt.Errorf("RemoteNetId: %w", err)
		}
	}
	if mask, ok := entry["RemoteMask"].(string); ok && mask != "" {
		if route.RemoteMask, err = ams.ParseNetId(mask); err != nil {
			return route, fmt.Errorf("RemoteMask: %w", err)
		}
	}
	return route, nil
}

// routeToMap renders a route as a JSON entry; optional fields are omitted
// while unset, keeping the file clean.
func routeToMap(route Route) map[string]any {
	entry := map[string]any{
		"Name":    route.Name,
		"Address": route.Address,
		"NetId":   route.NetID.String(),
	}
	if route.Type != "" {
		entry["Type"] = route.Type
	}
	if route.Unidirectional {
		entry["Unidirectional"] = true
	}
	if route.AutoConnect {
		entry["AutoConnect"] = true
	}
	if route.AutoConnectDelay != 0 {
		entry["AutoConnectDelay"] = route.AutoConnectDelay
	}
	if route.RemoteNetID != (ams.NetId{}) {
		entry["RemoteNetId"] = route.RemoteNetID.String()
	}
	if route.RemoteMask != (ams.NetId{}) {
		entry["RemoteMask"] = route.RemoteMask.String()
	}
	if route.Timeout != 0 {
		entry["Timeout"] = route.Timeout
	}
	if route.MaxFragment != 0 {
		entry["MaxFragment"] = route.MaxFragment
	}
	if route.AmsCompression != 0 {
		entry["AmsCompression"] = route.AmsCompression
	}
	if route.Flags != 0 {
		entry["Flags"] = route.Flags
	}
	return entry
}

// routeName reads the Name field without full route validation (used while
// scanning the table).
func routeName(entry map[string]any) string {
	name, _ := entry["Name"].(string)
	return name
}

// stringField reads a string field; missing fields yield the empty string.
func stringField(entry map[string]any, key string) (string, error) {
	value, ok := entry[key]
	if !ok || value == nil {
		return "", nil
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("field %q is not a string", key)
	}
	return text, nil
}

// boolField reads a boolean field; missing fields yield false.
func boolField(entry map[string]any, key string) (bool, error) {
	value, ok := entry[key]
	if !ok || value == nil {
		return false, nil
	}
	flag, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("field %q is not a boolean", key)
	}
	return flag, nil
}

// intField reads a numeric field (json.Number or float); missing fields
// yield zero.
func intField(entry map[string]any, key string) (int, error) {
	value, ok := entry[key]
	if !ok || value == nil {
		return 0, nil
	}
	switch number := value.(type) {
	case json.Number:
		parsed, err := number.Int64()
		if err != nil {
			return 0, fmt.Errorf("field %q is not an integer", key)
		}
		return int(parsed), nil
	case float64:
		return int(number), nil
	default:
		return 0, fmt.Errorf("field %q is not a number", key)
	}
}
