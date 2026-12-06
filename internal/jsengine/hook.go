package jsengine

import "github.com/easy-gateway/easy-gateway/internal/protocol"

// CallHook runs one adapter hook and folds its effect back into ctx, so the
// caller only names the hook it wants:
//
//	beforeRequest / beforeCreate / beforePoll / beforeCancel / beforeContent /
//	afterRequest            → merge the return into ctx.request (outbound)
//	afterCreate / afterPoll / afterCancel / afterContent → merge the return
//	                          into ctx.async
//	everything else         → just run it
//
// A hook the adapter does not implement is a no-op (ret is nil). The raw
// return value is handed back for hooks whose result the caller needs
// (afterResponse body, beforeSettle quote, afterUsage usage).
func CallHook(sess *Session, baseURL, name string) (any, *protocol.GatewayError) {
	if sess == nil || !sess.Has(name) {
		return nil, nil
	}
	ret, err := sess.Call(name)
	if err != nil {
		return nil, protocol.AsGateway(err, "adapter_"+name)
	}

	rb, err := ReadCtx(sess)
	if err != nil {
		return nil, protocol.NewError(protocol.ClassAdapter, "ctx_read", err.Error())
	}
	switch name {
	case "beforeRequest", "beforeCreate", "beforePoll", "beforeCancel", "beforeContent", "afterRequest":
		ApplyOutbound(rb.Request, ret, baseURL)
		_ = sess.SetCtxField("request", rb.Request)
	case "afterCreate", "afterPoll", "afterCancel", "afterContent":
		a := rb.Async
		if a == nil {
			a = &AsyncDoc{}
		}
		ApplyAsync(a, ret)
		_ = sess.SetCtxField("async", a)
	}
	if rb.Stop {
		if rb.Error != nil {
			return nil, HookErrorToProtocol(rb.Error)
		}
		return nil, protocol.NewError(protocol.ClassAdapter, "adapter_stopped", "adapter requested stop")
	}
	if rb.Error != nil {
		return nil, HookErrorToProtocol(rb.Error)
	}
	return ret, nil
}
