package main

type optionalStringFlag string

func (value *optionalStringFlag) String() string { return string(*value) }

func (value *optionalStringFlag) Set(next string) error {
	*value = optionalStringFlag(next)
	return nil
}

func (*optionalStringFlag) IsBoolFlag() bool { return true }
