package a3

import "errors"

func validatePiOptions(req Request) error {
	if (req.Pi.ForkBefore != "" || req.Pi.NavigateTo != "" || req.Pi.SetModel != "" || req.Pi.ThinkingLevel != "" || req.Pi.ReadTurnEntries) && req.Provider != Pi {
		return errors.New("pi turn options are only supported by the Pi runtime")
	}
	if req.Pi.ForkBefore != "" && req.Continuation == "" {
		return errors.New("a Pi fork needs a session to resume")
	}
	if req.Pi.NavigateTo != "" {
		if req.Continuation == "" {
			return errors.New("a Pi tree navigation needs a session to resume")
		}
		if req.Pi.NavigateCommand == "" {
			return errors.New("a Pi tree navigation needs a navigate command")
		}
	}
	return nil
}
