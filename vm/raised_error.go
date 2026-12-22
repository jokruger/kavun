package vm

import (
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// raisedError is the Go-level error used to propagate a raise() call through the VM. It carries a Kavun error value so
// the unwinder can hand it directly to recover() without re-wrapping.
type raisedError struct {
	val core.Value
	str string
	err error
}

func newRaisedError(v core.Value) error {
	var kind, str string
	var fatal bool
	var hint func() string
	category := errs.CategoryUser
	if v.Type == value.Error {
		o := (*core.Error)(v.Ptr)
		hint = o.Hint // a recovered runtime error raised again keeps its hint
		kind = o.Kind
		category = o.Category
		fatal = o.Fatal
		str = core.MessageText(o.Payload) // capped (core.MaxMessageLen): the value itself is carried whole
		if str == "" {
			str = core.RenderCapped(o.Payload, core.MaxMessageLen)
		}
	} else {
		str = "error: " + core.RenderCapped(v, core.MaxMessageLen)
	}

	return &raisedError{
		val: v,
		str: str,
		err: &errs.Error{
			Message:     str,
			Kind:        kind,
			Category:    category,
			Recoverable: !fatal,
			Hint:        hint,
		},
	}
}

func (r *raisedError) Error() string {
	return r.str
}

// Value exposes the underlying Kavun error value to the runtime.
func (r *raisedError) KavunValue() core.Value {
	return r.val
}

// Unwrap exposes an *errs.Error so errs.IsCritical can see the severity of a raise()d error. The fatality is taken
// from the boxed value.Error so a script-level error(payload, true) raised by the user is treated as Fatal and bypasses
// recover().
func (r *raisedError) Unwrap() error {
	return r.err
}
