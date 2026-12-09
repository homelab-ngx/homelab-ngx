package stacks

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// stateBus reads container and stack-unit states from systemd without
// starting a subprocess per stack. A nil stateBus (as in unit tests) uses
// batched systemctl calls through Service.r instead.
type stateBus interface {
	containerStates(ctx context.Context, names []string) (map[string]containerState, error)
	unitState(ctx context.Context, name string) (string, error)
	frozen(ctx context.Context, name string) (bool, error)
	unitStates(ctx context.Context, stack string, units []string) (map[string]Unit, error)
}

const (
	systemdBusName   = "org.freedesktop.systemd1"
	systemdBusPath   = dbus.ObjectPath("/org/freedesktop/systemd1")
	systemdMgrIface  = "org.freedesktop.systemd1.Manager"
	systemdUnitIface = "org.freedesktop.systemd1.Unit"
	dbusPropsIface   = "org.freedesktop.DBus.Properties"
	machineIface     = "org.freedesktop.machine1.Machine"
	// containerBusWait bounds reading a container's own systemd so a
	// container frozen between the freeze check and the call cannot stall
	// the request indefinitely.
	containerBusWait = 5 * time.Second
)

// dbusUnitStatus is one element of org.freedesktop.systemd1.Manager.ListUnitsByNames.
type dbusUnitStatus struct {
	Name        string
	Description string
	LoadState   string
	ActiveState string
	SubState    string
	Following   string
	Path        dbus.ObjectPath
	JobID       uint32
	JobType     string
	JobPath     dbus.ObjectPath
}

// systemdBus reads host and container systemd state directly over D-Bus:
// the host's system bus for stack units, scopes and machined leader PIDs,
// and each running container's own /run/dbus/system_bus_socket via
// /proc/<leader>/root for its service units.
type systemdBus struct {
	mu       sync.Mutex
	conn     *dbus.Conn
	procRoot string // defaults to "/proc"
}

func (b *systemdBus) proc() string {
	if b.procRoot != "" {
		return b.procRoot
	}
	return "/proc"
}

func (b *systemdBus) hostConn() (*dbus.Conn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn != nil && b.conn.Connected() {
		return b.conn, nil
	}
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	b.conn = c
	return c, nil
}

func (b *systemdBus) resetConn(c *dbus.Conn) {
	b.mu.Lock()
	if b.conn == c && !c.Connected() {
		b.conn = nil
	}
	b.mu.Unlock()
}

func (b *systemdBus) containerStates(ctx context.Context, names []string) (map[string]containerState, error) {
	out := make(map[string]containerState, len(names))
	if len(names) == 0 {
		return out, nil
	}
	conn, err := b.hostConn()
	if err != nil {
		return nil, err
	}
	query := make([]string, 0, len(names)*2)
	for _, name := range names {
		query = append(query, unitName(name), scopeName(name))
	}
	rows, err := listUnitsByNames(ctx, conn, query)
	if err != nil {
		b.resetConn(conn)
		return nil, err
	}
	byName := make(map[string]dbusUnitStatus, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}
	for _, name := range names {
		u := byName[unitName(name)]
		running := u.ActiveState == "active"
		var isFrozen bool
		var startedAt time.Time
		if running {
			if validUnitPath(u.Path) {
				if usec, ok := dbusPropUint64(ctx, conn, systemdBusName, u.Path, systemdUnitIface, "ActiveEnterTimestamp"); ok {
					if sec := int64(usec / 1_000_000); sec > 0 {
						startedAt = time.Unix(sec, 0).UTC()
					}
				}
			}
			if sc, ok := byName[scopeName(name)]; ok && sc.LoadState == "loaded" && validUnitPath(sc.Path) {
				if fs, err := dbusPropString(ctx, conn, systemdBusName, sc.Path, systemdUnitIface, "FreezerState"); err == nil {
					isFrozen = fs == "frozen" || fs == "freezing"
				}
			}
		}
		out[name] = containerState{running: running, frozen: isFrozen, startedAt: startedAt}
	}
	return out, nil
}

func (b *systemdBus) unitState(ctx context.Context, name string) (string, error) {
	conn, err := b.hostConn()
	if err != nil {
		return "", err
	}
	rows, err := listUnitsByNames(ctx, conn, []string{unitName(name)})
	if err != nil {
		b.resetConn(conn)
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	return rows[0].ActiveState, nil
}

func (b *systemdBus) frozen(ctx context.Context, name string) (bool, error) {
	conn, err := b.hostConn()
	if err != nil {
		return false, err
	}
	rows, err := listUnitsByNames(ctx, conn, []string{scopeName(name)})
	if err != nil {
		b.resetConn(conn)
		return false, err
	}
	if len(rows) == 0 || rows[0].LoadState != "loaded" || !validUnitPath(rows[0].Path) {
		return false, nil
	}
	fs, err := dbusPropString(ctx, conn, systemdBusName, rows[0].Path, systemdUnitIface, "FreezerState")
	if err != nil {
		b.resetConn(conn)
		return false, err
	}
	return fs == "frozen" || fs == "freezing", nil
}

func (b *systemdBus) unitStates(ctx context.Context, stack string, units []string) (map[string]Unit, error) {
	if len(units) == 0 {
		return map[string]Unit{}, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, containerBusWait)
	defer cancel()

	leader, err := b.machineLeader(callCtx, stack)
	if err != nil {
		if isDBusError(err, "org.freedesktop.machine1.NoSuchMachine") ||
			isDBusError(err, "org.freedesktop.DBus.Error.UnknownObject") {
			return map[string]Unit{}, nil
		}
		return nil, err
	}
	if leader == 0 {
		return map[string]Unit{}, nil
	}

	// Connecting straight to the container's system bus through its leader's
	// /proc root avoids spawning systemctl --machine= (and sd-bus's setns
	// helper forks). Across the container's user namespace, host root maps
	// to overflowuid (65534), and an empty EXTERNAL identity lets the
	// container's broker authenticate from SO_PEERCRED; org.freedesktop.systemd1
	// grants read-only unit queries to every user in its default policy.
	sockPath := filepath.Join(b.proc(), strconv.FormatUint(uint64(leader), 10), "root", "run", "dbus", "system_bus_socket")
	raw, err := (&net.Dialer{}).DialContext(callCtx, "unix", sockPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) ||
			errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, context.DeadlineExceeded) {
			return map[string]Unit{}, nil
		}
		return nil, err
	}
	if dl, ok := callCtx.Deadline(); ok {
		_ = raw.SetDeadline(dl)
	}
	cconn, err := dbus.NewConn(raw, dbus.WithContext(callCtx))
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	defer cconn.Close()

	if err := cconn.Auth([]dbus.Auth{dbus.AuthExternal("")}); err != nil {
		if callCtx.Err() != nil {
			return map[string]Unit{}, nil
		}
		return nil, err
	}
	if err := cconn.Hello(); err != nil {
		if callCtx.Err() != nil {
			return map[string]Unit{}, nil
		}
		return nil, err
	}

	out, err := readUnitStatesBus(callCtx, cconn, units)
	if err != nil && callCtx.Err() != nil {
		return map[string]Unit{}, nil
	}
	return out, err
}

func (b *systemdBus) machineLeader(ctx context.Context, stack string) (uint32, error) {
	conn, err := b.hostConn()
	if err != nil {
		return 0, err
	}
	var mpath dbus.ObjectPath
	err = conn.Object(machineBus, machinePath).CallWithContext(ctx, machineMgr+".GetMachine", 0, stack).Store(&mpath)
	if err != nil {
		b.resetConn(conn)
		return 0, err
	}
	var v dbus.Variant
	err = conn.Object(machineBus, mpath).CallWithContext(ctx, dbusPropsIface+".Get", 0, machineIface, "Leader").Store(&v)
	if err != nil {
		b.resetConn(conn)
		return 0, err
	}
	leader, _ := v.Value().(uint32)
	return leader, nil
}

// readUnitStatesBus reads the state of units from systemd on conn.
func readUnitStatesBus(ctx context.Context, conn *dbus.Conn, units []string) (map[string]Unit, error) {
	rows, err := listUnitsByNames(ctx, conn, units)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Unit, len(rows))
	for _, st := range rows {
		if st.Name == "" {
			continue
		}
		u := Unit{
			ActiveState: st.ActiveState,
			SubState:    st.SubState,
		}
		if st.ActiveState == "active" && validUnitPath(st.Path) {
			if usec, ok := dbusPropUint64(ctx, conn, systemdBusName, st.Path, systemdUnitIface, "ActiveEnterTimestamp"); ok {
				if sec := int64(usec / 1_000_000); sec > 0 {
					u.StartedAt = time.Unix(sec, 0)
				}
			}
		} else if st.LoadState == "loaded" && st.ActiveState == "inactive" && validUnitPath(st.Path) {
			u.Skipped = unitConditionSkippedBus(ctx, conn, st.Name, st.Path)
		}
		out[st.Name] = u
	}
	return out, nil
}

// unitConditionSkippedBus mirrors unitConditionSkipped over D-Bus for a
// loaded, inactive unit.
func unitConditionSkippedBus(ctx context.Context, conn *dbus.Conn, name string, path dbus.ObjectPath) bool {
	condRes, hasCondRes := dbusPropBool(ctx, conn, systemdBusName, path, systemdUnitIface, "ConditionResult")
	condTS, hasCondTS := dbusPropUint64(ctx, conn, systemdBusName, path, systemdUnitIface, "ConditionTimestampMonotonic")
	if hasCondRes && !condRes && hasCondTS && condTS > 0 {
		return true
	}
	if iface := unitResultInterface(name); iface != "" {
		if res, err := dbusPropString(ctx, conn, systemdBusName, path, iface, "Result"); err == nil && res == "exec-condition" {
			return true
		}
	}
	return false
}

func unitResultInterface(name string) string {
	switch {
	case strings.HasSuffix(name, ".service"):
		return "org.freedesktop.systemd1.Service"
	case strings.HasSuffix(name, ".socket"):
		return "org.freedesktop.systemd1.Socket"
	case strings.HasSuffix(name, ".timer"):
		return "org.freedesktop.systemd1.Timer"
	case strings.HasSuffix(name, ".mount"):
		return "org.freedesktop.systemd1.Mount"
	case strings.HasSuffix(name, ".path"):
		return "org.freedesktop.systemd1.Path"
	case strings.HasSuffix(name, ".scope"):
		return "org.freedesktop.systemd1.Scope"
	default:
		return ""
	}
}

func listUnitsByNames(ctx context.Context, conn *dbus.Conn, units []string) ([]dbusUnitStatus, error) {
	var rows []dbusUnitStatus
	err := conn.Object(systemdBusName, systemdBusPath).
		CallWithContext(ctx, systemdMgrIface+".ListUnitsByNames", 0, units).
		Store(&rows)
	return rows, err
}

func validUnitPath(p dbus.ObjectPath) bool {
	return p != "" && p != "/"
}

func dbusPropString(ctx context.Context, conn *dbus.Conn, dest string, path dbus.ObjectPath, iface, prop string) (string, error) {
	var v dbus.Variant
	if err := conn.Object(dest, path).CallWithContext(ctx, dbusPropsIface+".Get", 0, iface, prop).Store(&v); err != nil {
		return "", err
	}
	s, _ := v.Value().(string)
	return s, nil
}

func dbusPropBool(ctx context.Context, conn *dbus.Conn, dest string, path dbus.ObjectPath, iface, prop string) (bool, bool) {
	var v dbus.Variant
	if err := conn.Object(dest, path).CallWithContext(ctx, dbusPropsIface+".Get", 0, iface, prop).Store(&v); err != nil {
		return false, false
	}
	b, ok := v.Value().(bool)
	return b, ok
}

func dbusPropUint64(ctx context.Context, conn *dbus.Conn, dest string, path dbus.ObjectPath, iface, prop string) (uint64, bool) {
	var v dbus.Variant
	if err := conn.Object(dest, path).CallWithContext(ctx, dbusPropsIface+".Get", 0, iface, prop).Store(&v); err != nil {
		return 0, false
	}
	n, ok := v.Value().(uint64)
	return n, ok
}

func isDBusError(err error, name string) bool {
	var de dbus.Error
	return errors.As(err, &de) && de.Name == name
}
