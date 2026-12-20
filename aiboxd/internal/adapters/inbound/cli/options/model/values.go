package model

import "strings"

// InputValue is the shared string flag that remembers whether it was SET and by which source.
type InputValue struct {
	Value string
	From  Provided
}

func (v *InputValue) String() string { return v.Value }

func (v *InputValue) Set(s string) error {
	v.Value = s
	v.From.take(SourceFlag)
	return nil
}

func (v *InputValue) Get() any { return v.Value }

func (v *InputValue) set(s string, from Source) {
	v.Value = s
	v.From.take(from)
}

func (v *InputValue) Carried(s Source) { v.From.From = s }

// SetInputValue is the write a non-flag source makes, recording that source.
func SetInputValue(v *InputValue, s string, from Source) { v.set(s, from) }

// GIDPolicyValue is -gid-policy: a string flag that remembers its source.
type GIDPolicyValue struct {
	Raw  string
	From Provided
}

func (v *GIDPolicyValue) String() string { return v.Raw }

func (v *GIDPolicyValue) Set(s string) error {
	v.Raw = s
	v.From.take(SourceFlag)
	return nil
}

func (v *GIDPolicyValue) Get() any { return v.Raw }

func (v *GIDPolicyValue) set(s string, from Source) {
	v.Raw = s
	v.From.take(from)
}

// SetGIDPolicy is the write a non-flag source makes, recording that source.
func SetGIDPolicy(v *GIDPolicyValue, s string, from Source) { v.set(s, from) }

// DNSValue accumulates -dns: one or more addresses, comma-separated or repeated.
type DNSValue struct {
	Raw    []string
	IsSet  bool
	Source Source
}

func (d *DNSValue) String() string {
	if d == nil {
		return ""
	}
	return strings.Join(d.Raw, ",")
}

func (d *DNSValue) Set(v string) error {
	if d.Source < SourceFlag {
		d.Raw = nil
	}
	d.IsSet = true
	d.Source = SourceFlag
	d.Raw = append(d.Raw, v)
	return nil
}

func (d *DNSValue) carried(s Source) {
	d.IsSet = true
	d.Source = s
}

func (d *DNSValue) carriedList(list []string, s Source) {
	d.IsSet = true
	d.Source = s
	d.Raw = append([]string(nil), list...)
}

// CarryDNS records that a non-flag source supplied the value.
func CarryDNS(d *DNSValue, s Source) { d.carried(s) }

// CarryDNSList replaces the accumulated list with one a non-flag source supplied.
func CarryDNSList(d *DNSValue, list []string, s Source) { d.carriedList(list, s) }
