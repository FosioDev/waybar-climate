package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/godbus/dbus/v5"
)

const (
	dadjetVID uint16 = 0x04D9
	dadjetPID uint16 = 0xA052
	bthomeUID        = "0000fcd2-0000-1000-8000-00805f9b34fb"
)

var dadjetKey = [8]byte{0xC4, 0xC6, 0xC0, 0x92, 0x40, 0x23, 0xDC, 0x96}

type config struct {
	waybar     bool
	waybarIcon bool
	debug      bool
	mac        string
	icon       string
	co2Warn    int
	co2Crit    int
	humLow     float64
	batWarn    int
	batCrit    int
	warnColor  string
	critColor  string
	co2Timeout time.Duration
	bleTimeout time.Duration
}

type state struct {
	mu       sync.Mutex
	co2      *int
	co2Temp  *float64
	bleTemp  *float64
	humidity *float64
	battery  *int
	lastCO2  time.Time
	lastBLE  time.Time
	lastOut  string
	cfg      config
}

func (s *state) touchBLE() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastBLE = time.Now()
}

func (s *state) updateDadjet(co2 *int, temp *float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastCO2 = time.Now()
	if co2 != nil {
		s.co2 = co2
	}
	if temp != nil {
		s.co2Temp = temp
	}
	s.emitLocked()
}

func (s *state) clearDadjet() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.co2 == nil && s.co2Temp == nil {
		return
	}
	s.co2 = nil
	s.co2Temp = nil
	s.emitLocked()
}

func (s *state) updateBLE(temp, hum *float64, bat *int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastBLE = time.Now()
	if temp != nil {
		s.bleTemp = temp
	}
	if hum != nil {
		s.humidity = hum
	}
	if bat != nil {
		s.battery = bat
	}
	s.emitLocked()
}

func (s *state) lastBLEAge() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastBLE.IsZero() {
		return time.Hour
	}
	return time.Since(s.lastBLE)
}

func (s *state) expireLoop() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for range t.C {
		s.mu.Lock()
		changed := false
		if (s.co2 != nil || s.co2Temp != nil) && time.Since(s.lastCO2) > s.cfg.co2Timeout {
			if s.cfg.debug {
				log.Printf("co2 stale (>%s), resetting", s.cfg.co2Timeout)
			}
			s.co2 = nil
			s.co2Temp = nil
			changed = true
		}
		if (s.bleTemp != nil || s.humidity != nil || s.battery != nil) && time.Since(s.lastBLE) > s.cfg.bleTimeout {
			if s.cfg.debug {
				log.Printf("ble stale (>%s), fallback temp to co2 sensor", s.cfg.bleTimeout)
			}
			s.bleTemp = nil
			s.humidity = nil
			s.battery = nil
			changed = true
		}
		if changed {
			s.emitLocked()
		}
		s.mu.Unlock()
	}
}

func colorize(s string, sev int, cfg config) string {
	switch sev {
	case 2:
		return fmt.Sprintf("<span color='%s' weight='bold'>%s</span>", cfg.critColor, s)
	case 1:
		return fmt.Sprintf("<span color='%s'>%s</span>", cfg.warnColor, s)
	default:
		return s
	}
}

func marshalJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimRight(buf.String(), "\n")
}

func (s *state) severities() (co2Sev, humSev, batSev int) {
	if s.co2 != nil {
		switch {
		case *s.co2 >= s.cfg.co2Crit:
			co2Sev = 2
		case *s.co2 >= s.cfg.co2Warn:
			co2Sev = 1
		}
	}
	if s.humidity != nil && *s.humidity < s.cfg.humLow {
		humSev = 2
	}
	if s.battery != nil {
		switch {
		case *s.battery <= s.cfg.batCrit:
			batSev = 2
		case *s.battery <= s.cfg.batWarn:
			batSev = 1
		}
	}
	return co2Sev, humSev, batSev
}

func (s *state) emitLocked() {
	co2Val := "--"
	if s.co2 != nil {
		co2Val = strconv.Itoa(*s.co2)
	}

	activeTemp := s.bleTemp
	if activeTemp == nil {
		activeTemp = s.co2Temp
	}
	tempVal := "--.-"
	if activeTemp != nil {
		tempVal = fmt.Sprintf("%.1f", *activeTemp)
	}

	humVal := "--"
	if s.humidity != nil {
		humVal = fmt.Sprintf("%.0f", *s.humidity)
	}

	if !s.cfg.waybar && !s.cfg.waybarIcon {
		line := fmt.Sprintf("\U000f07e4 %s \U000f050f %s° \U000f058e %s%%", co2Val, tempVal, humVal)
		if line != s.lastOut {
			s.lastOut = line
			if s.cfg.debug {
				fmt.Println(line)
			} else {
				fmt.Printf("\r\033[K%s", line)
			}
		}
		return
	}

	co2Sev, humSev, batSev := s.severities()

	if s.cfg.waybarIcon {
		maxSev := max(co2Sev, humSev, batSev)
		class := "normal"
		if maxSev == 1 {
			class = "warning"
		} else if maxSev == 2 {
			class = "critical"
		}

		bleTempStr := "--.-"
		if s.bleTemp != nil {
			bleTempStr = fmt.Sprintf("%.1f", *s.bleTemp)
		}
		batStr := "--"
		if s.battery != nil {
			batStr = strconv.Itoa(*s.battery)
		}
		co2TempStr := "--.-"
		if s.co2Temp != nil {
			co2TempStr = fmt.Sprintf("%.1f", *s.co2Temp)
		}

		tooltip := fmt.Sprintf(
			"<b>Xiaomi LYWSD03MMC</b>\n  \U000f050f %s°C   %s   %s\n<b>Dadjet CO2</b>\n  %s   \U000f050f %s°C",
			bleTempStr,
			colorize(fmt.Sprintf("\U000f058e %s%%", humVal), humSev, s.cfg),
			colorize(fmt.Sprintf("\U000f0079 %s%%", batStr), batSev, s.cfg),
			colorize(fmt.Sprintf("\U000f07e4 %s ppm", co2Val), co2Sev, s.cfg),
			co2TempStr,
		)

		line := marshalJSON(struct {
			Text    string `json:"text"`
			Tooltip string `json:"tooltip"`
			Class   string `json:"class"`
		}{
			Text:    colorize(s.cfg.icon, maxSev, s.cfg),
			Tooltip: tooltip,
			Class:   class,
		})
		if line != s.lastOut {
			s.lastOut = line
			fmt.Println(line)
		}
		return
	}

	text := fmt.Sprintf(
		"%s \U000f050f %s° %s",
		colorize(fmt.Sprintf("\U000f07e4 %s", co2Val), co2Sev, s.cfg),
		tempVal,
		colorize(fmt.Sprintf("\U000f058e %s%%", humVal), humSev, s.cfg),
	)
	line := marshalJSON(struct {
		Text string `json:"text"`
	}{Text: text})
	if line != s.lastOut {
		s.lastOut = line
		fmt.Println(line)
	}
}

// ---------------------------------------------------------------- Даджет (hidraw)

func findAndOpen(vid, pid uint16) (int, error) {
	entries, err := filepath.Glob("/sys/class/hidraw/hidraw*")
	if err != nil {
		return -1, err
	}
	var lastErr error
	for _, sysDir := range entries {
		uevent, err := os.ReadFile(filepath.Join(sysDir, "device", "uevent"))
		if err != nil || !matchHIDID(string(uevent), vid, pid) {
			continue
		}
		devPath := "/dev/" + filepath.Base(sysDir)
		fd, err := syscall.Open(devPath, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
		if err != nil {
			lastErr = err
			continue
		}
		return fd, nil
	}
	if lastErr != nil {
		return -1, lastErr
	}
	return -1, os.ErrNotExist
}

func matchHIDID(uevent string, vid, pid uint16) bool {
	for line := range strings.SplitSeq(uevent, "\n") {
		if !strings.HasPrefix(line, "HID_ID=") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(line, "HID_ID="), ":")
		if len(parts) != 3 {
			continue
		}
		v, e1 := strconv.ParseUint(parts[1], 16, 32)
		p, e2 := strconv.ParseUint(parts[2], 16, 32)
		if e1 == nil && e2 == nil && uint16(v) == vid && uint16(p) == pid {
			return true
		}
	}
	return false
}

func sendFeatureReport(fd int, key [8]byte) error {
	const (
		iocNRShift   = 0
		iocTypeShift = 8
		iocSizeShift = 16
		iocDirShift  = 30
		iocRW        = 1 | 2
	)
	var rep [9]byte
	copy(rep[1:], key[:])
	ioctl := uintptr((iocRW << iocDirShift) | (len(rep) << iocSizeShift) | ('H' << iocTypeShift) | (0x06 << iocNRShift))
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctl, uintptr(unsafe.Pointer(&rep[0])))
	if errno != 0 {
		return errno
	}
	return nil
}

func decryptDadjet(data [8]byte) [8]byte {
	cstate := [8]byte{0x48, 0x74, 0x65, 0x6D, 0x70, 0x39, 0x39, 0x65}
	shuffle := [8]int{2, 4, 0, 7, 1, 6, 5, 3}
	var p1, p2, p3, out [8]byte
	for i, j := range shuffle {
		p1[j] = data[i]
	}
	for i := range 8 {
		p2[i] = p1[i] ^ dadjetKey[i]
	}
	for i := range 8 {
		p3[i] = (p2[i] >> 3) | (p2[(i+7)%8] << 5)
	}
	for i := range 8 {
		ctmp := (cstate[i] >> 4) | (cstate[i] << 4)
		out[i] = p3[i] - ctmp
	}
	return out
}

func runDadjet(st *state) {
	for {
		fd, err := findAndOpen(dadjetVID, dadjetPID)
		if err != nil {
			time.Sleep(3 * time.Second)
			continue
		}
		if err := sendFeatureReport(fd, dadjetKey); err != nil {
			_ = syscall.Close(fd)
			time.Sleep(3 * time.Second)
			continue
		}

		var buf [8]byte
		for {
			n, err := syscall.Read(fd, buf[:])
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if err != nil {
				log.Printf("dadjet read: %v", err)
				break
			}
			if n < 8 {
				continue
			}
			d := buf
			if d[4] != 0x0D {
				d = decryptDadjet(buf)
			}
			if d[4] != 0x0D || d[0]+d[1]+d[2] != d[3] {
				continue
			}
			val := uint16(d[1])<<8 | uint16(d[2])
			switch d[0] {
			case 0x50:
				v := int(val)
				st.updateDadjet(&v, nil)
			case 0x42:
				t := float64(val)/16.0 - 273.15
				st.updateDadjet(nil, &t)
			}
		}
		_ = syscall.Close(fd)
		st.clearDadjet()
		time.Sleep(3 * time.Second)
	}
}

// ---------------------------------------------------------------- Xiaomi BLE (BlueZ D-Bus + BTHome v2)

func parseBTHome(b []byte) (pktID *byte, temp, hum *float64, bat *int) {
	if len(b) < 2 || (b[0]&0xE0) != 0x40 || (b[0]&0x01) != 0 {
		return nil, nil, nil, nil
	}
	for i := 1; i < len(b); {
		id := b[i]
		i++
		switch id {
		case 0x00:
			if i+1 > len(b) {
				return
			}
			v := b[i]
			pktID = &v
			i += 1
		case 0x01:
			if i+1 > len(b) {
				return
			}
			v := int(b[i])
			bat = &v
			i += 1
		case 0x02:
			if i+2 > len(b) {
				return
			}
			v := float64(int16(binary.LittleEndian.Uint16(b[i:i+2]))) * 0.01
			temp = &v
			i += 2
		case 0x03:
			if i+2 > len(b) {
				return
			}
			v := float64(binary.LittleEndian.Uint16(b[i:i+2])) * 0.01
			hum = &v
			i += 2
		case 0x0C:
			i += 2
		case 0x45:
			if i+2 > len(b) {
				return
			}
			v := float64(int16(binary.LittleEndian.Uint16(b[i:i+2]))) * 0.1
			temp = &v
			i += 2
		case 0x2E:
			if i+1 > len(b) {
				return
			}
			v := float64(b[i])
			hum = &v
			i += 1
		default:
			return
		}
	}
	return pktID, temp, hum, bat
}

func extractServiceData(path string, targetSuffix string, props map[string]dbus.Variant, st *state) {
	isTarget := strings.HasSuffix(strings.ToUpper(path), targetSuffix)
	if isTarget && st.cfg.debug {
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		log.Printf("bluez target event %s props=%v", path, keys)
	}

	sdVar, ok := props["ServiceData"]
	if !ok {
		return
	}
	sd, ok := sdVar.Value().(map[string]dbus.Variant)
	if !ok {
		return
	}
	for uuid, v := range sd {
		if !strings.EqualFold(uuid, bthomeUID) {
			continue
		}
		raw, ok := v.Value().([]byte)
		if !ok {
			continue
		}
		pktID, temp, hum, bat := parseBTHome(raw)
		if st.cfg.debug {
			log.Printf("bthome rx path=%s match=%v raw=%x pktID=%v temp=%v hum=%v bat=%v",
				path, isTarget, raw, derefB(pktID), derefF(temp), derefF(hum), derefI(bat))
		}
		if isTarget {
			st.touchBLE()
			if temp != nil || hum != nil || bat != nil {
				st.updateBLE(temp, hum, bat)
			}
		}
	}
}

func derefB(p *byte) any {
	if p == nil {
		return nil
	}
	return *p
}

func derefF(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func derefI(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func startLEDiscovery(adapter dbus.BusObject, debug bool) error {
	if debug {
		log.Printf("bluez: StartDiscovery (le, DuplicateData=true)")
	}
	filter := map[string]dbus.Variant{
		"Transport":     dbus.MakeVariant("le"),
		"DuplicateData": dbus.MakeVariant(true),
	}
	_ = adapter.Call("org.bluez.Adapter1.SetDiscoveryFilter", 0, filter).Err

	err := adapter.Call("org.bluez.Adapter1.StartDiscovery", 0).Err
	if err != nil {
		var de dbus.Error
		if (errors.As(err, &de) && de.Name == "org.bluez.Error.InProgress") ||
			strings.Contains(err.Error(), "already in progress") {
			return nil
		}
	}
	return err
}

func runBLE(st *state, mac string) {
	if mac == "" {
		return
	}
	suffix := "/DEV_" + strings.ReplaceAll(strings.ToUpper(mac), ":", "_")
	for {
		if err := watchBlueZ(st, suffix); err != nil {
			if st.cfg.debug {
				log.Printf("bluez watch exited: %v", err)
			}
		}
		time.Sleep(2 * time.Second)
	}
}

func watchBlueZ(st *state, suffix string) error {
	conn, err := dbus.ConnectSystemBus()
	if err != nil {
		return err
	}
	defer conn.Close()

	var objs map[dbus.ObjectPath]map[string]map[string]dbus.Variant
	if err := conn.Object("org.bluez", "/").Call("org.freedesktop.DBus.ObjectManager.GetManagedObjects", 0).Store(&objs); err != nil {
		return err
	}

	paths := make([]string, 0, len(objs))
	for p := range objs {
		paths = append(paths, string(p))
	}
	sort.Strings(paths)

	var adapterPath dbus.ObjectPath
	for _, p := range paths {
		ifaces := objs[dbus.ObjectPath(p)]
		if ad, ok := ifaces["org.bluez.Adapter1"]; ok {
			powered, _ := ad["Powered"].Value().(bool)
			if adapterPath == "" || powered {
				adapterPath = dbus.ObjectPath(p)
				if powered {
					break
				}
			}
		}
	}
	for _, p := range paths {
		if dev, ok := objs[dbus.ObjectPath(p)]["org.bluez.Device1"]; ok {
			extractServiceData(p, suffix, dev, st)
		}
	}
	if adapterPath == "" {
		return errors.New("no bluetooth adapter found")
	}
	if st.cfg.debug {
		log.Printf("bluez: using adapter %s, waiting for %s", adapterPath, suffix)
	}

	for _, opts := range [][]dbus.MatchOption{
		{
			dbus.WithMatchSender("org.bluez"),
			dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged"),
		},
		{
			dbus.WithMatchSender("org.bluez"),
			dbus.WithMatchInterface("org.freedesktop.DBus.ObjectManager"),
			dbus.WithMatchMember("InterfacesAdded"),
		},
		{
			dbus.WithMatchInterface("org.freedesktop.DBus"),
			dbus.WithMatchMember("NameOwnerChanged"),
			dbus.WithMatchArg(0, "org.bluez"),
		},
	} {
		if err := conn.AddMatchSignal(opts...); err != nil {
			return err
		}
	}

	sigCh := make(chan *dbus.Signal, 64)
	conn.Signal(sigCh)

	adapter := conn.Object("org.bluez", adapterPath)
	if err := startLEDiscovery(adapter, st.cfg.debug); err != nil {
		return err
	}
	defer adapter.Call("org.bluez.Adapter1.StopDiscovery", 0)

	watchdog := time.NewTicker(15 * time.Second)
	defer watchdog.Stop()

	for {
		select {
		case sig, ok := <-sigCh:
			if !ok {
				return errors.New("dbus signal channel closed")
			}
			switch sig.Name {
			case "org.freedesktop.DBus.NameOwnerChanged":
				return errors.New("org.bluez service restarted")

			case "org.freedesktop.DBus.Properties.PropertiesChanged":
				if len(sig.Body) < 2 {
					continue
				}
				iface, _ := sig.Body[0].(string)
				props, ok := sig.Body[1].(map[string]dbus.Variant)
				if !ok {
					continue
				}
				if sig.Path == adapterPath && iface == "org.bluez.Adapter1" {
					if v, exists := props["Discovering"]; exists {
						if disc, ok := v.Value().(bool); ok && !disc {
							// Проверяем текущее состояние, чтобы не реагировать на старый сигнал из очереди
							cur, err := adapter.GetProperty("org.bluez.Adapter1.Discovering")
							if err == nil {
								if stillOff, ok := cur.Value().(bool); ok && !stillOff {
									if st.cfg.debug {
										log.Printf("bluez: Discovering=false, restarting")
									}
									if err := startLEDiscovery(adapter, st.cfg.debug); err != nil {
										return err
									}
								}
							}
						}
					}
					continue
				}
				if iface == "org.bluez.Device1" {
					extractServiceData(string(sig.Path), suffix, props, st)
				}

			case "org.freedesktop.DBus.ObjectManager.InterfacesAdded":
				if len(sig.Body) < 2 {
					continue
				}
				if p, ok := sig.Body[0].(dbus.ObjectPath); ok {
					if ifaces, ok := sig.Body[1].(map[string]map[string]dbus.Variant); ok {
						if props, ok := ifaces["org.bluez.Device1"]; ok {
							extractServiceData(string(p), suffix, props, st)
						}
					}
				}
			}

		case <-watchdog.C:
			if st.lastBLEAge() > 30*time.Second {
				if st.cfg.debug {
					log.Printf("bluez: no packets for >30s, resetting discovery session")
				}
				_ = adapter.Call("org.bluez.Adapter1.StopDiscovery", 0).Err
				time.Sleep(300 * time.Millisecond)
				if err := startLEDiscovery(adapter, st.cfg.debug); err != nil {
					return err
				}
			}
		}
	}
}

func resolveMAC(macFlag string) string {
	if mac := strings.TrimSpace(macFlag); mac != "" {
		return mac
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(cfgDir, "waybar-climate-mac"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func main() {
	var cfg config
	flag.BoolVar(&cfg.waybar, "waybar", false, "output JSON lines for Waybar")
	flag.BoolVar(&cfg.debug, "debug", false, "log BLE/timeout events to stderr")
	flag.StringVar(&cfg.mac, "mac", "", "Xiaomi LYWSD03MMC MAC address")
	flag.IntVar(&cfg.co2Warn, "co2-warn", 800, "CO2 warning threshold")
	flag.IntVar(&cfg.co2Crit, "co2-crit", 1200, "CO2 critical threshold")
	flag.Float64Var(&cfg.humLow, "hum-low", 40, "humidity low threshold")
	flag.StringVar(&cfg.warnColor, "warn-color", "#e0af68", "Pango hex color for warning")
	flag.StringVar(&cfg.critColor, "crit-color", "#f7768e", "Pango hex color for critical")
	flag.DurationVar(&cfg.co2Timeout, "co2-timeout", 30*time.Second, "reset CO2 if stale")
	flag.DurationVar(&cfg.bleTimeout, "ble-timeout", 45*time.Second, "reset BLE if stale")
	flag.BoolVar(&cfg.waybarIcon, "waybar-icon", false, "output compact Waybar icon with detailed tooltip")
	flag.StringVar(&cfg.icon, "icon", "\U000f0f54", "icon used in --waybar-icon mode")
	flag.IntVar(&cfg.batWarn, "bat-warn", 20, "Xiaomi battery warning threshold")
	flag.IntVar(&cfg.batCrit, "bat-crit", 10, "Xiaomi battery critical threshold")
	flag.Parse()
	cfg.mac = resolveMAC(cfg.mac)

	st := &state{cfg: cfg}
	st.mu.Lock()
	st.emitLocked()
	st.mu.Unlock()

	go st.expireLoop()
	go runDadjet(st)
	go runBLE(st, cfg.mac)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	if !cfg.waybar && !cfg.waybarIcon && !cfg.debug {
		fmt.Println()
	}
}
