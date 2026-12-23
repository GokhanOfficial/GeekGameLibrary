// SPDX-License-Identifier: AGPL-3.0-or-later

package textfold

import "testing"

func TestFold(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "Pokémon": "pokemon", "POKÉMON": "pokemon", "ŞEHİR": "sehir", "şehir": "sehir",
		"ISPARTA": "isparta", "ılık": "ilik", "İzmir": "izmir", "Ōkami 2": "okami 2",
	} {
		if got := Fold(in); got != want {
			t.Errorf("Fold(%q) = %q, want %q", in, got, want)
		}
	}
}
