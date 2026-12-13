// SPDX-License-Identifier: AGPL-3.0-or-later

package matching

import "testing"

func TestNormalizeTable(t *testing.T) {
	cases := []struct{ in, want string }{
		// case, punctuation, symbols
		{"Portal 2", "portal 2"},
		{"PORTAL  2 ", "portal 2"},
		{"Half-Life: Alyx", "half life alyx"},
		{"Half-Life - Alyx", "half life alyx"},
		{"Assassin's Creed", "assassins creed"},
		{"Assassin’s Creed", "assassins creed"},
		{"Sid Meier's Civilization® VI", "sid meiers civilization 6"},
		{"DOOM™", "doom"},
		{"Hollow Knight©", "hollow knight"},
		{"Tom Clancy's Rainbow Six® Siege", "tom clancys rainbow six siege"},
		{"Dungeons & Dragons", "dungeons and dragons"},
		{"Dungeons and Dragons", "dungeons and dragons"},
		{"STAR WARS™ Jedi: Fallen Order™", "star wars jedi fallen order"},
		// diacritics
		{"Pokémon Café", "pokemon cafe"},
		{"Ōkami HD", "okami hd"},
		{"Şişli ISTANBUL", "sisli istanbul"},
		{"İstanbul", "istanbul"},
		{"Ünterwelt", "unterwelt"},
		// leading articles
		{"The Witcher 3: Wild Hunt", "witcher 3 wild hunt"},
		{"Witcher 3 Wild Hunt", "witcher 3 wild hunt"},
		{"A Plague Tale: Innocence", "plague tale innocence"},
		{"An Elder Scrolls Thing", "elder scrolls thing"},
		{"The", "the"},
		// Single letters can be part of a name, even after the first token.
		{"Grand Theft Auto V", "grand theft auto v"},
		{"Grand Theft Auto 5", "grand theft auto 5"},
		{"Final Fantasy VII", "final fantasy 7"},
		{"Final Fantasy X-2", "final fantasy x 2"},
		{"Mafia IV", "mafia 4"},
		{"Final Fantasy IX", "final fantasy 9"},
		{"Mafia III", "mafia 3"},
		{"Doom II", "doom 2"},
		{"Civilization XX", "civilization 20"},
		{"X Rebirth", "x rebirth"},   // first token is never converted
		{"Half-Life", "half life"},   // "life" is no numeral
		{"Mix Master", "mix master"}, // not a numeral up to XX
		{"I Am Alive", "i am alive"}, // lone "I" is a word
		{"Resident Evil 4", "resident evil 4"},
		// packaging editions are removed
		{"The Witcher 3: Wild Hunt - Game of the Year Edition", "witcher 3 wild hunt"},
		{"Borderlands 2: Game of the Year Edition", "borderlands 2"},
		{"Borderlands: Game Of The Year", "borderlands"},
		{"Fallout 3 GOTY", "fallout 3"},
		{"Fallout 3 - GOTY Edition", "fallout 3"},
		{"Metro 2033 Redux Deluxe Edition", "metro 2033 redux"},
		{"Cyberpunk 2077 (Deluxe Edition)", "cyberpunk 2077"},
		{"Cyberpunk 2077: Ultimate Edition", "cyberpunk 2077"},
		{"Sleeping Dogs: Definitive Edition", "sleeping dogs definitive edition"},
		{"Fallout: New Vegas Ultimate Edition", "fallout new vegas"},
		{"Divinity: Original Sin 2 - Digital Deluxe Edition", "divinity original sin 2"},
		{"Hades Standard Edition", "hades"},
		{"Skyrim Special Edition", "skyrim"},
		{"Dishonored Collector's Edition", "dishonored"},
		{"Dishonored Complete Edition", "dishonored"},
		{"Game Complete Deluxe Edition", "game"},
		{"Ultimate Edition", "ultimate edition"}, // never reduced to nothing
		// different products stay different
		{"Mafia: Definitive Edition", "mafia definitive edition"},
		{"Dark Souls: Remastered", "dark souls remastered"},
		{"Baldur's Gate: Enhanced Edition", "baldurs gate enhanced edition"},
		{"Age of Empires II HD", "age of empires 2 hd"},
		{"Metro 2033 Redux", "metro 2033 redux"},
		{"Resident Evil 2 Remake", "resident evil 2 remake"},
		{"Tomb Raider Anniversary", "tomb raider anniversary"},
		{"Complete", "complete"},
		{"Deluxe", "deluxe"},
		// degenerate
		{"", ""},
		{"   ", ""},
		{"™®", ""},
		{"!!!", ""},
	}
	for _, c := range cases {
		if got := Normalize(c.in); got != c.want {
			t.Errorf("Normalize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizeMatchesSameGame(t *testing.T) {
	groups := [][]string{
		{"The Witcher 3: Wild Hunt", "Witcher 3 - Wild Hunt", "THE WITCHER® 3: WILD HUNT - Game of the Year Edition"},
		{"Grand Theft Auto V", "Grand Theft Auto V: Premium Edition"},
		{"Pokémon Quest", "Pokemon Quest"},
		{"Sid Meier's Civilization VI", "Sid Meiers Civilization 6", "Sid Meier’s Civilization® VI"},
	}
	for _, g := range groups {
		want := Normalize(g[0])
		for _, title := range g[1:] {
			if got := Normalize(title); got != want {
				t.Errorf("Normalize(%q) = %q, want same as %q (%q)", title, got, g[0], want)
			}
		}
	}
}

func TestNormalizeKeepsDistinctGamesApart(t *testing.T) {
	pairs := [][2]string{
		{"Mega Man X", "Mega Man 10"},
		{"Final Fantasy X", "Final Fantasy 10"},
		{"Street Fighter V", "Street Fighter 5"},
		{"Game i", "Game 1"},
		{"i", "1"},
		{"Borderlands 2", "Borderlands 3"},
		{"Borderlands", "Borderlands 2"},
		{"Borderlands 2", "Borderlands: The Pre-Sequel"},
		{"Mafia", "Mafia: Definitive Edition"},
		{"Mafia II", "Mafia III"},
		{"Final Fantasy VII", "Final Fantasy VII Remake"},
		{"Final Fantasy X", "Final Fantasy X-2"},
		{"Portal", "Portal 2"},
		{"Dark Souls", "Dark Souls II"},
		{"Dark Souls", "Dark Souls: Remastered"},
		{"Doom", "Doom Eternal"},
		{"Doom (1993)", "Doom (2016)"},
		{"Resident Evil 4", "Resident Evil 4 Remake"},
		{"Age of Empires II", "Age of Empires II: Definitive Edition"},
	}
	for _, p := range pairs {
		if a, b := Normalize(p[0]), Normalize(p[1]); a == b {
			t.Errorf("%q and %q must stay separate games, both normalize to %q", p[0], p[1], a)
		}
	}
}

func TestSortTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"The Witcher 3", "Witcher 3"},
		{"the witcher", "witcher"},
		{"A Plague Tale: Innocence", "Plague Tale: Innocence"},
		{"An Alien Game", "Alien Game"},
		{"Anthem", "Anthem"},
		{"Theatrhythm", "Theatrhythm"},
		{"A", "A"},
		{"The ", "The"},
		{"  The   Last of Us ", "Last of Us"},
		{"Half-Life", "Half-Life"},
		{"", ""},
	}
	for _, c := range cases {
		if got := SortTitle(c.in); got != c.want {
			t.Errorf("SortTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
