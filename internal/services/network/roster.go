package network

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"
)

// RosterAction is what a roster record does to its subject.
type RosterAction string

const (
	// RosterAdmit adds the subject with its public key.
	RosterAdmit RosterAction = "admit"
	// RosterRename sets the subject's display name. Only the subject itself
	// signs a rename.
	RosterRename RosterAction = "rename"
	// RosterRemove ends the subject's membership. Records of the subject up
	// to AcceptedSequence stay valid.
	RosterRemove RosterAction = "remove"
)

// RosterRecord is one signed change to the members of a network. Each
// signer numbers its own records from 1; the number orders them without any
// clock agreement between nodes.
type RosterRecord struct {
	// NetworkID is empty on the genesis record: the network id is the
	// SHA-256 of that record, so it cannot be inside it.
	NetworkID        string       `json:"network_id,omitempty"`
	NetworkName      string       `json:"network_name,omitempty"`
	SignerNodeID     string       `json:"signer_node_id"`
	SignerSequence   int64        `json:"signer_sequence"`
	Action           RosterAction `json:"action"`
	SubjectNodeID    string       `json:"subject_node_id"`
	SubjectPublicKey []byte       `json:"subject_public_key,omitempty"`
	SubjectName      string       `json:"subject_name,omitempty"`
	AcceptedSequence int64        `json:"accepted_sequence,omitempty"`
	CreatedAt        time.Time    `json:"created_at"`
}

// SignedRecord is a roster record as it travels: the exact bytes the
// signature covers plus the signature.
type SignedRecord struct {
	Body      []byte `json:"body"`
	Signature []byte `json:"signature"`
}

func signRecord(identity Identity, record RosterRecord) (SignedRecord, error) {
	body, err := json.Marshal(record)
	if err != nil {
		return SignedRecord{}, fmt.Errorf("encode roster record: %w", err)
	}
	return SignedRecord{Body: body, Signature: ed25519.Sign(identity.Private, body)}, nil
}

func (signed SignedRecord) decode() (RosterRecord, error) {
	var record RosterRecord
	if err := json.Unmarshal(signed.Body, &record); err != nil {
		return RosterRecord{}, fmt.Errorf("decode roster record: %w", err)
	}
	if record.SignerNodeID == "" || record.SubjectNodeID == "" || record.SignerSequence < 1 {
		return RosterRecord{}, errors.New("roster record misses its signer, subject or sequence")
	}
	switch record.Action {
	case RosterAdmit, RosterRename, RosterRemove:
	default:
		return RosterRecord{}, fmt.Errorf("roster record has unknown action %q", record.Action)
	}
	return record, nil
}

// digestOf returns the SHA-256 hex of a record body.
func digestOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Member is one node the roster admitted, removed ones included.
type Member struct {
	NodeID     string
	PublicKey  ed25519.PublicKey
	Name       string
	AdmittedBy string
	Removed    bool
	RemovedBy  string
	Faulty     bool
}

type storedRecord struct {
	signed SignedRecord
	record RosterRecord
}

// Roster holds every roster record of one network and derives its members.
// Every node holding the same records derives the same members. Roster is
// not safe for concurrent use; the network runtime guards it.
type Roster struct {
	networkID string
	records   map[string]map[int64]storedRecord
	faulty    map[string]bool
}

func newRoster(networkID string) *Roster {
	return &Roster{networkID: networkID, records: map[string]map[int64]storedRecord{}, faulty: map[string]bool{}}
}

// add stores a record. It reports whether the roster changed. Two different
// records with one signer and sequence mark the signer faulty; every node
// keeps the one with the lower digest, so all nodes converge.
func (roster *Roster) add(signed SignedRecord) (bool, error) {
	record, err := signed.decode()
	if err != nil {
		return false, err
	}
	if record.NetworkID != roster.networkID && digestOf(signed.Body) != roster.networkID {
		return false, fmt.Errorf("roster record belongs to network %q", record.NetworkID)
	}
	bySequence := roster.records[record.SignerNodeID]
	if bySequence == nil {
		bySequence = map[int64]storedRecord{}
		roster.records[record.SignerNodeID] = bySequence
	}
	existing, ok := bySequence[record.SignerSequence]
	if ok {
		if bytes.Equal(existing.signed.Body, signed.Body) {
			return false, nil
		}
		roster.faulty[record.SignerNodeID] = true
		if digestOf(signed.Body) >= digestOf(existing.signed.Body) {
			return true, nil
		}
	}
	bySequence[record.SignerSequence] = storedRecord{signed: signed, record: record}
	return true, nil
}

// digest returns, per signer, the highest sequence held without gaps below
// it. A signer with a gap reads 0, so a peer sends every record of it.
func (roster *Roster) digest() map[string]int64 {
	output := make(map[string]int64, len(roster.records))
	for signer, bySequence := range roster.records {
		var highest int64
		for sequence := range bySequence {
			highest = max(highest, sequence)
		}
		if int64(len(bySequence)) != highest {
			highest = 0
		}
		output[signer] = highest
	}
	return output
}

// missing returns the records a peer with the given digest lacks.
func (roster *Roster) missing(peer map[string]int64) []SignedRecord {
	output := []SignedRecord{}
	for signer, bySequence := range roster.records {
		known := peer[signer]
		for sequence, stored := range bySequence {
			if sequence > known {
				output = append(output, stored.signed)
			}
		}
	}
	return output
}

// all returns every stored record.
func (roster *Roster) all() []SignedRecord {
	return roster.missing(map[string]int64{})
}

// highestSequence returns the highest sequence stored for a signer.
func (roster *Roster) highestSequence(signer string) int64 {
	var highest int64
	for sequence := range roster.records[signer] {
		highest = max(highest, sequence)
	}
	return highest
}

// sortedRecords returns stored records ordered by signer and sequence, so
// derivation never depends on map order.
func (roster *Roster) sortedRecords() []storedRecord {
	output := []storedRecord{}
	for _, bySequence := range roster.records {
		for _, stored := range bySequence {
			output = append(output, stored)
		}
	}
	sort.Slice(output, func(i, j int) bool {
		if output[i].record.SignerNodeID != output[j].record.SignerNodeID {
			return output[i].record.SignerNodeID < output[j].record.SignerNodeID
		}
		return output[i].record.SignerSequence < output[j].record.SignerSequence
	})
	return output
}

// genesis returns the founder's admit: the record whose digest is the
// network id, self-signed with sequence 1.
func (roster *Roster) genesis() (storedRecord, error) {
	for _, stored := range roster.sortedRecords() {
		if digestOf(stored.signed.Body) != roster.networkID {
			continue
		}
		record := stored.record
		if record.Action != RosterAdmit || record.SignerNodeID != record.SubjectNodeID || record.SignerSequence != 1 {
			return storedRecord{}, errors.New("genesis record is not a self admit with sequence 1")
		}
		key := ed25519.PublicKey(record.SubjectPublicKey)
		if len(key) != ed25519.PublicKeySize || NodeIDFor(key) != record.SubjectNodeID {
			return storedRecord{}, errors.New("genesis record key does not match its node id")
		}
		if !ed25519.Verify(key, stored.signed.Body, stored.signed.Signature) {
			return storedRecord{}, errors.New("genesis record signature fails")
		}
		return stored, nil
	}
	return storedRecord{}, errors.New("roster holds no genesis record")
}

// networkName returns the name the founder gave the network.
func (roster *Roster) networkName() string {
	genesis, err := roster.genesis()
	if err != nil {
		return ""
	}
	return genesis.record.NetworkName
}

// members derives every admitted node. Validity has a fixed point: a remove
// can cut the valid prefix of a signer, which can drop admits and removes
// that signer made after it. Derivation repeats until the cuts stop moving.
func (roster *Roster) members() (map[string]*Member, error) {
	genesis, err := roster.genesis()
	if err != nil {
		return nil, err
	}
	records := roster.sortedRecords()
	verified := map[string]bool{}
	limits := map[string]int64{}
	var keys map[string]ed25519.PublicKey
	var admittedBy map[string]string
	var removedBy map[string]string
	for iteration := 0; iteration <= len(records)+1; iteration++ {
		keys = map[string]ed25519.PublicKey{genesis.record.SubjectNodeID: ed25519.PublicKey(genesis.record.SubjectPublicKey)}
		admittedBy = map[string]string{genesis.record.SubjectNodeID: ""}
		valid := func(stored storedRecord) bool {
			signer := stored.record.SignerNodeID
			key, ok := keys[signer]
			if !ok {
				return false
			}
			if limit, cut := limits[signer]; cut && stored.record.SignerSequence > limit {
				return false
			}
			cacheKey := signer + "\x00" + fmt.Sprint(stored.record.SignerSequence)
			result, seen := verified[cacheKey]
			if !seen {
				result = ed25519.Verify(key, stored.signed.Body, stored.signed.Signature)
				verified[cacheKey] = result
			}
			return result
		}
		for grew := true; grew; {
			grew = false
			for _, stored := range records {
				record := stored.record
				if record.Action != RosterAdmit {
					continue
				}
				if _, known := keys[record.SubjectNodeID]; known || !valid(stored) {
					continue
				}
				key := ed25519.PublicKey(record.SubjectPublicKey)
				if len(key) != ed25519.PublicKeySize || NodeIDFor(key) != record.SubjectNodeID {
					continue
				}
				keys[record.SubjectNodeID] = key
				admittedBy[record.SubjectNodeID] = record.SignerNodeID
				grew = true
			}
		}
		nextLimits := map[string]int64{}
		removedBy = map[string]string{}
		for _, stored := range records {
			record := stored.record
			if record.Action != RosterRemove || !valid(stored) {
				continue
			}
			if current, ok := nextLimits[record.SubjectNodeID]; !ok || record.AcceptedSequence < current {
				nextLimits[record.SubjectNodeID] = record.AcceptedSequence
				removedBy[record.SubjectNodeID] = record.SignerNodeID
			}
		}
		if equalLimits(limits, nextLimits) {
			break
		}
		limits = nextLimits
	}
	output := make(map[string]*Member, len(keys))
	for nodeID, key := range keys {
		_, removed := limits[nodeID]
		output[nodeID] = &Member{
			NodeID:     nodeID,
			PublicKey:  key,
			AdmittedBy: admittedBy[nodeID],
			Removed:    removed,
			RemovedBy:  removedBy[nodeID],
			Faulty:     roster.faulty[nodeID],
		}
	}
	names := map[string]int64{}
	for _, stored := range records {
		record := stored.record
		member, ok := output[record.SubjectNodeID]
		if !ok || record.SubjectName == "" {
			continue
		}
		if limit, cut := limits[record.SignerNodeID]; cut && record.SignerSequence > limit {
			continue
		}
		switch {
		case record.Action == RosterAdmit && member.Name == "" && admitterOf(admittedBy, record.SubjectNodeID) == record.SignerNodeID:
			member.Name = record.SubjectName
		case record.Action == RosterRename && record.SignerNodeID == record.SubjectNodeID && record.SignerSequence > names[record.SubjectNodeID]:
			if ed25519.Verify(member.PublicKey, stored.signed.Body, stored.signed.Signature) {
				member.Name = record.SubjectName
				names[record.SubjectNodeID] = record.SignerSequence
			}
		}
	}
	return output, nil
}

// admitterOf returns who signed the admit of a node. The founder admitted
// itself in the genesis record.
func admitterOf(admittedBy map[string]string, nodeID string) string {
	if signer := admittedBy[nodeID]; signer != "" {
		return signer
	}
	return nodeID
}

func equalLimits(first, second map[string]int64) bool {
	if len(first) != len(second) {
		return false
	}
	for key, value := range first {
		if other, ok := second[key]; !ok || other != value {
			return false
		}
	}
	return true
}
