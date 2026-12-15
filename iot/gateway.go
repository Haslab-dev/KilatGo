package iot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	kilat "github.com/Haslab-dev/KilatGo"
)

// --- Device Shadow ---

// ShadowDocument represents the synchronized state of an IoT device.
type ShadowDocument struct {
	DeviceID  string         `json:"device_id"`
	Reported  map[string]any `json:"reported"`
	Desired   map[string]any `json:"desired"`
	Delta     map[string]any `json:"delta,omitempty"`
	Version   int64          `json:"version"`
	UpdatedAt time.Time      `json:"updated_at"`
}

// ShadowStore manages in-memory device shadows and publishes delta updates
// to an optional MQTT Broker.
type ShadowStore struct {
	mu      sync.RWMutex
	broker  *Broker
	shadows map[string]*ShadowDocument
}

// NewShadowStore creates a ShadowStore backed by broker (may be nil for offline use).
func NewShadowStore(broker *Broker) *ShadowStore {
	return &ShadowStore{
		broker:  broker,
		shadows: make(map[string]*ShadowDocument),
	}
}

// UpdateReported merges state into the device's reported state and publishes
// any remaining delta to `$things/<deviceID>/shadow/update/delta`.
func (s *ShadowStore) UpdateReported(deviceID string, state map[string]any) error {
	if deviceID == "" {
		return errors.New("iot/shadow: empty deviceID")
	}
	return s.update(deviceID, state, true)
}

// UpdateDesired merges state into the device's desired state and publishes
// any resulting delta to `$things/<deviceID>/shadow/update/delta`.
func (s *ShadowStore) UpdateDesired(deviceID string, state map[string]any) error {
	if deviceID == "" {
		return errors.New("iot/shadow: empty deviceID")
	}
	return s.update(deviceID, state, false)
}

func (s *ShadowStore) update(deviceID string, state map[string]any, isReported bool) error {
	s.mu.Lock()
	doc, ok := s.shadows[deviceID]
	if !ok {
		doc = &ShadowDocument{
			DeviceID: deviceID,
			Reported: make(map[string]any),
			Desired:  make(map[string]any),
		}
		s.shadows[deviceID] = doc
	}
	if isReported {
		mergeShadowMap(doc.Reported, state)
	} else {
		mergeShadowMap(doc.Desired, state)
	}
	doc.Version++
	doc.UpdatedAt = time.Now().UTC()
	doc.Delta = computeShadowDelta(doc.Desired, doc.Reported)

	deltaCopy := cloneShadowMap(doc.Delta)
	docCopy := cloneShadowDoc(doc)
	broker := s.broker
	s.mu.Unlock()

	if broker != nil {
		if raw, err := json.Marshal(docCopy); err == nil {
			broker.Publish("$things/"+deviceID+"/shadow/update/accepted", raw, false)
		}
		if len(deltaCopy) > 0 {
			payload := map[string]any{
				"state":     deltaCopy,
				"version":   docCopy.Version,
				"timestamp": docCopy.UpdatedAt.Unix(),
			}
			if raw, err := json.Marshal(payload); err == nil {
				broker.Publish("$things/"+deviceID+"/shadow/update/delta", raw, false)
			}
		}
	}
	return nil
}

// Get returns a copy of the device's ShadowDocument and true if it exists.
func (s *ShadowStore) Get(deviceID string) (ShadowDocument, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc, ok := s.shadows[deviceID]
	if !ok {
		return ShadowDocument{}, false
	}
	return cloneShadowDoc(doc), true
}

// Delta returns the current desired-vs-reported delta for deviceID.
func (s *ShadowStore) Delta(deviceID string) map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	doc, ok := s.shadows[deviceID]
	if !ok {
		return nil
	}
	return computeShadowDelta(doc.Desired, doc.Reported)
}

func mergeShadowMap(dst, src map[string]any) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		if srcSub, ok := v.(map[string]any); ok {
			if dstSub, ok := dst[k].(map[string]any); ok {
				mergeShadowMap(dstSub, srcSub)
				continue
			}
			newSub := make(map[string]any, len(srcSub))
			mergeShadowMap(newSub, srcSub)
			dst[k] = newSub
			continue
		}
		dst[k] = v
	}
}

func computeShadowDelta(desired, reported map[string]any) map[string]any {
	var delta map[string]any
	for k, dv := range desired {
		rv, exists := reported[k]
		if !exists {
			if delta == nil {
				delta = make(map[string]any)
			}
			delta[k] = cloneShadowValue(dv)
			continue
		}
		dMap, dIsMap := dv.(map[string]any)
		rMap, rIsMap := rv.(map[string]any)
		if dIsMap && rIsMap {
			sub := computeShadowDelta(dMap, rMap)
			if len(sub) > 0 {
				if delta == nil {
					delta = make(map[string]any)
				}
				delta[k] = sub
			}
			continue
		}
		if !reflect.DeepEqual(dv, rv) {
			if delta == nil {
				delta = make(map[string]any)
			}
			delta[k] = cloneShadowValue(dv)
		}
	}
	return delta
}

func cloneShadowDoc(doc *ShadowDocument) ShadowDocument {
	return ShadowDocument{
		DeviceID:  doc.DeviceID,
		Reported:  cloneShadowMap(doc.Reported),
		Desired:   cloneShadowMap(doc.Desired),
		Delta:     cloneShadowMap(doc.Delta),
		Version:   doc.Version,
		UpdatedAt: doc.UpdatedAt,
	}
}

func cloneShadowMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneShadowValue(v)
	}
	return out
}

func cloneShadowValue(v any) any {
	if m, ok := v.(map[string]any); ok {
		return cloneShadowMap(m)
	}
	if s, ok := v.([]any); ok {
		cp := make([]any, len(s))
		for i, elem := range s {
			cp[i] = cloneShadowValue(elem)
		}
		return cp
	}
	return v
}

// --- OTA Firmware Manager ---

// OTAFirmware describes a single firmware binary in an OTA manifest.
type OTAFirmware struct {
	Version string `json:"version"`
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	URL     string `json:"url"`
}

// OTAManifest is the JSON payload served at <prefix>/manifest.json.
type OTAManifest struct {
	Version   string        `json:"version,omitempty"`
	SHA256    string        `json:"sha256,omitempty"`
	Size      int64         `json:"size,omitempty"`
	URL       string        `json:"url,omitempty"`
	Firmwares []OTAFirmware `json:"firmwares"`
}

// OTAManager serves OTA firmware manifests and binaries with RFC 9110 Byte-Range support.
type OTAManager struct {
	Prefix string
	Dir    string
}

// NewOTAManager creates an OTAManager serving firmware files from dir under prefix.
func NewOTAManager(prefix, dir string) *OTAManager {
	p := "/" + strings.Trim(prefix, "/")
	if p == "/" {
		p = ""
	}
	return &OTAManager{
		Prefix: p,
		Dir:    dir,
	}
}

// Manifest scans Dir and returns an OTAManifest containing SHA-256 checksums, sizes, and URLs.
func (m *OTAManager) Manifest() (OTAManifest, error) {
	entries, err := os.ReadDir(m.Dir)
	if err != nil {
		return OTAManifest{}, err
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	var list []OTAFirmware
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		name := entry.Name()
		full := filepath.Join(m.Dir, name)
		info, err := entry.Info()
		if err != nil {
			continue
		}
		sum, err := fileSHA256(full)
		if err != nil {
			continue
		}
		ver := strings.TrimSuffix(name, filepath.Ext(name))
		list = append(list, OTAFirmware{
			Version: ver,
			File:    name,
			SHA256:  sum,
			Size:    info.Size(),
			URL:     m.Prefix + "/firmware/" + name,
		})
	}

	manifest := OTAManifest{Firmwares: list}
	if len(list) > 0 {
		latest := list[len(list)-1]
		manifest.Version = latest.Version
		manifest.SHA256 = latest.SHA256
		manifest.Size = latest.Size
		manifest.URL = latest.URL
	}
	return manifest, nil
}

// RegisterRoutes mounts `<prefix>/manifest.json` and `<prefix>/firmware/:file` on app.
func (m *OTAManager) RegisterRoutes(app *kilat.App) {
	app.GET(m.Prefix+"/manifest.json", func(c *kilat.Ctx) error {
		manifest, err := m.Manifest()
		if err != nil {
			return c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return c.JSON(http.StatusOK, manifest)
	})

	app.GET(m.Prefix+"/firmware/:file", func(c *kilat.Ctx) error {
		name := filepath.Base(c.Param("file"))
		if name == "." || name == ".." || name == "" {
			return c.SendStatus(http.StatusBadRequest)
		}
		full := filepath.Join(m.Dir, name)
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			return c.SendStatus(http.StatusNotFound)
		}
		return c.SendFile(full)
	})
}

// RegisterOTARoutes is a convenience helper that creates an OTAManager and
// registers `<prefix>/manifest.json` and `<prefix>/firmware/:file` on app.
func RegisterOTARoutes(app *kilat.App, prefix, dir string) *OTAManager {
	m := NewOTAManager(prefix, dir)
	m.RegisterRoutes(app)
	return m
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
