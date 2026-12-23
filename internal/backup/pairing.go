package backup

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// KindFileYard is another FileYard's backup slot. It speaks the same protocol
// as a rest-server; only the way the address and password are entered differs.
const KindFileYard = "fileyard"

const pairingPrefix = "fyb1."

// Pairing is what a pairing code carries: an address and the credentials for
// one slot. It gives access to storage, not to the backup's contents.
type Pairing struct {
	URL    string `json:"u"`
	Slot   string `json:"s"`
	Secret string `json:"k"`
}

func (p Pairing) Code() string {
	b, _ := json.Marshal(p)
	return pairingPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// RepoURL is the address of the slot for restic.
func (p Pairing) RepoURL() string {
	return strings.TrimRight(p.URL, "/") + "/restic/" + p.Slot
}

func ParsePairing(code string) (Pairing, error) {
	var p Pairing
	// Mail and chat programs wrap long words.
	code = strings.Join(strings.Fields(code), "")
	raw, ok := strings.CutPrefix(code, pairingPrefix)
	if !ok {
		return p, invalid("that is not a pairing code; it starts with %s", pairingPrefix)
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &p) != nil || p.URL == "" || p.Slot == "" || p.Secret == "" {
		return p, invalid("the pairing code is incomplete; copy all of it")
	}
	return p, nil
}
