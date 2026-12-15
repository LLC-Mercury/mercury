package flow

// Check tests inputs against the form the same way a run does, so a caller
// can refuse bad values before the run (a trigger's fixed inputs, say).
// Errors are *InputError.
func (f *AppForm) Check(in map[string]any) error {
	st := startNode{Inputs: f.Inputs}
	_, err := st.cleanInputs(in)
	return err
}
