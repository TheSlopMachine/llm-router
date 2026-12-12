package network

import (
	"testing"
	"time"
)

type rosterFixture struct {
	t         *testing.T
	networkID string
	roster    *Roster
	sequences map[string]int64
}

func newRosterFixture(t *testing.T, founder Identity) *rosterFixture {
	t.Helper()
	genesis, err := signRecord(founder, RosterRecord{
		NetworkName: "lab", SignerNodeID: founder.NodeID, SignerSequence: 1, Action: RosterAdmit,
		SubjectNodeID: founder.NodeID, SubjectPublicKey: founder.Public, SubjectName: "founder", CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("sign genesis: %v", err)
	}
	fixture := &rosterFixture{t: t, networkID: digestOf(genesis.Body), sequences: map[string]int64{founder.NodeID: 1}}
	fixture.roster = newRoster(fixture.networkID)
	if _, err := fixture.roster.add(genesis); err != nil {
		t.Fatalf("add genesis: %v", err)
	}
	return fixture
}

func (fixture *rosterFixture) sign(signer Identity, record RosterRecord) SignedRecord {
	fixture.t.Helper()
	fixture.sequences[signer.NodeID]++
	record.NetworkID = fixture.networkID
	record.SignerNodeID = signer.NodeID
	record.SignerSequence = fixture.sequences[signer.NodeID]
	signed, err := signRecord(signer, record)
	if err != nil {
		fixture.t.Fatalf("sign record: %v", err)
	}
	if _, err := fixture.roster.add(signed); err != nil {
		fixture.t.Fatalf("add record: %v", err)
	}
	return signed
}

func (fixture *rosterFixture) admit(signer, subject Identity, name string) {
	fixture.sign(signer, RosterRecord{Action: RosterAdmit, SubjectNodeID: subject.NodeID, SubjectPublicKey: subject.Public, SubjectName: name})
}

func (fixture *rosterFixture) members() map[string]*Member {
	fixture.t.Helper()
	members, err := fixture.roster.members()
	if err != nil {
		fixture.t.Fatalf("derive members: %v", err)
	}
	return members
}

func mustIdentity(t *testing.T) Identity {
	t.Helper()
	identity, err := newIdentity()
	if err != nil {
		t.Fatalf("new identity: %v", err)
	}
	return identity
}

func current(members map[string]*Member, nodeID string) bool {
	member, ok := members[nodeID]
	return ok && !member.Removed
}

func TestRosterGenesisNamesFounder(t *testing.T) {
	founder := mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	members := fixture.members()
	if len(members) != 1 || !current(members, founder.NodeID) || members[founder.NodeID].Name != "founder" {
		t.Fatalf("members = %+v, want the founder named founder", members)
	}
	if fixture.roster.networkName() != "lab" {
		t.Fatalf("network name = %q, want lab", fixture.roster.networkName())
	}
}

func TestRosterRejectsInventedFounder(t *testing.T) {
	founder := mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	impostor := mustIdentity(t)
	forged, err := signRecord(impostor, RosterRecord{NetworkID: fixture.networkID, SignerNodeID: impostor.NodeID, SignerSequence: 1, Action: RosterAdmit, SubjectNodeID: impostor.NodeID, SubjectPublicKey: impostor.Public})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := fixture.roster.add(forged); err != nil {
		t.Fatalf("add: %v", err)
	}
	if current(fixture.members(), impostor.NodeID) {
		t.Fatal("a self admit outside genesis made the signer a member")
	}
}

func TestRosterAdmitChainAndRename(t *testing.T) {
	founder, second, third := mustIdentity(t), mustIdentity(t), mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	fixture.admit(founder, second, "second")
	fixture.admit(second, third, "third")
	fixture.sign(third, RosterRecord{Action: RosterRename, SubjectNodeID: third.NodeID, SubjectName: "renamed"})
	fixture.sign(second, RosterRecord{Action: RosterRename, SubjectNodeID: third.NodeID, SubjectName: "hijacked"})
	members := fixture.members()
	if !current(members, second.NodeID) || !current(members, third.NodeID) {
		t.Fatalf("members = %+v, want second and third admitted", members)
	}
	if members[third.NodeID].Name != "renamed" {
		t.Fatalf("third name = %q, want the self rename only", members[third.NodeID].Name)
	}
	if members[third.NodeID].AdmittedBy != second.NodeID {
		t.Fatalf("third admitted by %q, want second", members[third.NodeID].AdmittedBy)
	}
}

func TestRosterRemovedSignerCannotAdmitLater(t *testing.T) {
	founder, rogue, early, late := mustIdentity(t), mustIdentity(t), mustIdentity(t), mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	fixture.admit(founder, rogue, "rogue")
	fixture.admit(rogue, early, "early")
	accepted := fixture.sequences[rogue.NodeID]
	fixture.sign(founder, RosterRecord{Action: RosterRemove, SubjectNodeID: rogue.NodeID, AcceptedSequence: accepted})
	fixture.admit(rogue, late, "late")
	members := fixture.members()
	if current(members, rogue.NodeID) {
		t.Fatal("removed node is still a member")
	}
	if !current(members, early.NodeID) {
		t.Fatal("an admit inside the accepted prefix lost its member")
	}
	if current(members, late.NodeID) {
		t.Fatal("an admit after the removal counts")
	}
}

func TestRosterLowestAcceptedSequenceWins(t *testing.T) {
	founder, other, subject, admitted := mustIdentity(t), mustIdentity(t), mustIdentity(t), mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	fixture.admit(founder, other, "other")
	fixture.admit(founder, subject, "subject")
	before := fixture.sequences[subject.NodeID]
	fixture.admit(subject, admitted, "admitted")
	fixture.sign(founder, RosterRecord{Action: RosterRemove, SubjectNodeID: subject.NodeID, AcceptedSequence: fixture.sequences[subject.NodeID]})
	fixture.sign(other, RosterRecord{Action: RosterRemove, SubjectNodeID: subject.NodeID, AcceptedSequence: before})
	members := fixture.members()
	if current(members, admitted.NodeID) {
		t.Fatal("the lowest accepted sequence does not apply")
	}
	if members[subject.NodeID].RemovedBy != other.NodeID {
		t.Fatalf("removed by %q, want the remover with the lowest cut", members[subject.NodeID].RemovedBy)
	}
}

func TestRosterEquivocationConverges(t *testing.T) {
	founder, first, second := mustIdentity(t), mustIdentity(t), mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	recordFor := func(subject Identity) SignedRecord {
		signed, err := signRecord(founder, RosterRecord{NetworkID: fixture.networkID, SignerNodeID: founder.NodeID, SignerSequence: 2, Action: RosterAdmit, SubjectNodeID: subject.NodeID, SubjectPublicKey: subject.Public})
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return signed
	}
	one, two := recordFor(first), recordFor(second)
	orders := [][]SignedRecord{{one, two}, {two, one}}
	results := []string{}
	for _, order := range orders {
		roster := newRoster(fixture.networkID)
		for _, signed := range append(fixture.roster.all(), order...) {
			if _, err := roster.add(signed); err != nil {
				t.Fatalf("add: %v", err)
			}
		}
		members, err := roster.members()
		if err != nil {
			t.Fatalf("members: %v", err)
		}
		if !members[founder.NodeID].Faulty {
			t.Fatal("equivocating signer is not marked faulty")
		}
		kept := first.NodeID
		if !current(members, first.NodeID) {
			kept = second.NodeID
		}
		results = append(results, kept)
	}
	if results[0] != results[1] {
		t.Fatalf("arrival order changes the kept record: %v", results)
	}
}

func TestRosterDigestReportsGaps(t *testing.T) {
	founder, second, third := mustIdentity(t), mustIdentity(t), mustIdentity(t)
	fixture := newRosterFixture(t, founder)
	fixture.admit(founder, second, "second")
	fixture.admit(founder, third, "third")
	gapped := newRoster(fixture.networkID)
	for _, signed := range fixture.roster.all() {
		decoded, err := signed.decode()
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if decoded.SignerSequence == 2 {
			continue
		}
		if _, err := gapped.add(signed); err != nil {
			t.Fatalf("add: %v", err)
		}
	}
	if digest := gapped.digest(); digest[founder.NodeID] != 0 {
		t.Fatalf("digest with a gap = %d, want 0", digest[founder.NodeID])
	}
	missing := fixture.roster.missing(gapped.digest())
	if len(missing) != 3 {
		t.Fatalf("missing = %d records, want every record of the gapped signer", len(missing))
	}
}

func TestRosterValidationAndEdgeCases(t *testing.T) {
	founder := mustIdentity(t)
	fixture := newRosterFixture(t, founder)

	if _, err := fixture.roster.add(SignedRecord{Body: []byte("{bad")}); err == nil {
		t.Fatal("invalid JSON record must fail")
	}
	wrongNet, _ := signRecord(founder, RosterRecord{NetworkID: "other", SignerNodeID: founder.NodeID, SignerSequence: 2, Action: RosterAdmit, SubjectNodeID: founder.NodeID})
	if _, err := fixture.roster.add(wrongNet); err == nil {
		t.Fatal("wrong network record must fail")
	}
	badAction, _ := signRecord(founder, RosterRecord{NetworkID: fixture.networkID, SignerNodeID: founder.NodeID, SignerSequence: 2, Action: "unknown", SubjectNodeID: founder.NodeID})
	if _, err := fixture.roster.add(badAction); err == nil {
		t.Fatal("unknown action must fail")
	}
	if _, err := newRoster("missing").members(); err == nil {
		t.Fatal("empty roster without genesis must fail")
	}
}
