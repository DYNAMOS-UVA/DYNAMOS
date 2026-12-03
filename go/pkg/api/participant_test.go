package api

import "testing"

func TestValidParticipantDID(t *testing.T) {
	cases := map[string]bool{
		"did:web:localhost%3A9999":                                 true,
		"did:web:identityhub.provider.svc.cluster.local%3A7083:vu": true,
		"did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK": true,
		"":                                  false,
		"did:":                              false,
		"did:web:":                          false,
		"did::x":                            false,
		"did:Web:x":                         false,
		"did:web:x y":                       false,
		"DID:web:x":                         false,
		"jorrit.stutterheim@cloudnation.nl": false,
		"mailto:user@uva.nl":                false,
		" did:web:x":                        false,
		"did:web:x\n":                       false,
	}
	for subject, want := range cases {
		if got := ValidParticipantDID(subject); got != want {
			t.Errorf("ValidParticipantDID(%q) = %v, want %v", subject, got, want)
		}
	}
}
