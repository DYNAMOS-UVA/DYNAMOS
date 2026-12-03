package api

import "regexp"

// participantDID matches the DID syntax (W3C DID Core): "did:", a method
// name of lowercase letters and digits, ":", and a method-specific id
// without whitespace. It checks the shape only; it does not resolve the
// DID.
var participantDID = regexp.MustCompile(`^did:[a-z0-9]+:\S+$`)

// ValidParticipantDID reports whether subject can be the subject of a
// participant token. A DSP participant is always identified by its DID
// (the verified "iss" of its DAT). Agreements in etcd are keyed by the
// same string, so a participant token whose subject is a user name could
// act for that user.
func ValidParticipantDID(subject string) bool {
	return participantDID.MatchString(subject)
}
