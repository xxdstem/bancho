package lazer

import (
	"errors"
	"math"
	"strings"
)

const (
	maxSubmittedScore = 1_000_000_000_000
	standardMax       = 1_000_000
	classicBase       = 100_000
	osuClassicScale   = 32.57
	taikoClassicScale = 1109
	catchClassicScale = 21.62
)

// classicModMask checks for Classic gameplay and returns the stable mod mask
// when the combination can be compared on the map leaderboard.
func classicModMask(mods []Mod) (*uint32, error) {
	seen := make(map[string]bool, len(mods))
	acronyms := make([]string, 0, len(mods))
	defaultSettings := true
	for _, mod := range mods {
		acronym := strings.ToUpper(strings.TrimSpace(mod.Acronym))
		if acronym != mod.Acronym || seen[acronym] {
			return nil, errors.New("Invalid or duplicate mod acronym.")
		}
		if acronym == "SV2" || acronym == "V2" {
			return nil, errors.New("ScoreV2 submissions are disabled.")
		}
		seen[acronym] = true
		acronyms = append(acronyms, acronym)
		defaultSettings = defaultSettings && len(mod.Settings) == 0
	}
	if !seen["CL"] {
		return nil, errors.New("The Classic (CL) mod is required for score submission.")
	}
	if !defaultSettings || seen["NM"] {
		return nil, nil
	}
	mask, err := parseLegacyMods(acronyms)
	if err != nil {
		return nil, nil
	}
	return mask, nil
}

// The solo protocol supplies the standardised total even when the client displays
// Classic. Apply the same conversion as lazer's GetDisplayScore.
func classicTotal(score Score) (int64, error) {
	if score.TotalScore <= 0 {
		return 0, errors.New("Score must be positive.")
	}
	objects := basicJudgementCount(score.MaximumStatistics)
	total := float64(score.TotalScore)
	switch score.RulesetID {
	case 0:
		total = (objects*objects*osuClassicScale + classicBase) * total / standardMax
	case 1:
		total = (objects*taikoClassicScale + classicBase) * total / standardMax
	case 2:
		scaled := total / standardMax * objects
		total = scaled*scaled*catchClassicScale + total/10
	}
	if total > maxSubmittedScore {
		return 0, errors.New("Classic score is out of range.")
	}
	return int64(math.RoundToEven(total)), nil
}

func basicJudgementCount(statistics map[string]int) float64 {
	var count float64
	for _, result := range []string{"miss", "meh", "ok", "good", "great", "perfect"} {
		count += float64(statistics[result])
	}
	return count
}

// lazer sorts and displays scores from the standardised total on the wire.
// Invert its Classic display conversion for stable rows and preserve their raw points separately.
func legacyClientTotal(points int64, mode int, maximum map[string]int) int64 {
	if points <= 0 || mode == 3 {
		return points
	}
	objects, total := basicJudgementCount(maximum), float64(points)
	switch mode {
	case 0:
		total = total * standardMax / (objects*objects*osuClassicScale + classicBase)
	case 1:
		total = total * standardMax / (objects*taikoClassicScale + classicBase)
	case 2:
		// Solve the quadratic in the catch display formula for the standardised score.
		scaled := objects / standardMax
		quadratic, linear := scaled*scaled*catchClassicScale, 0.1
		total = 2 * total / (linear + math.Sqrt(linear*linear+4*quadratic*total))
	}
	if total >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(math.RoundToEven(total))
}

func aheadOnLeaderboard(points, id, otherPoints, otherID int64) bool {
	return points > otherPoints || (points == otherPoints && id < otherID)
}
