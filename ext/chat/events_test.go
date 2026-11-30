package chat_test

import (
	"reflect"
	"testing"

	"github.com/mmokit/mmokit"
	"github.com/mmokit/mmokit/ext/chat"
	"github.com/mmokit/mmokit/ext/chat/chattest"
)

// TestRegister_ServerEventTypeIDsRegistered asserts that, after Register,
// every chat-emitted server event is present in the process's server-event
// registry under a non-zero typeID that maps back to the same type.
func TestRegister_ServerEventTypeIDsRegistered(t *testing.T) {
	p := mmokit.New(mmokit.Config{Mode: "all", CellsX: 1, CellsY: 1, Headless: true})
	opts := chat.DefaultServiceOpts()
	opts.Repository = chattest.NewMock()
	if err := chat.Register(p, opts); err != nil {
		t.Fatal(err)
	}

	for _, sample := range []any{
		(*chat.ChatMessageEvent)(nil),
		(*chat.ChatDMEvent)(nil),
		(*chat.ChatMemberJoinedEvent)(nil),
		(*chat.ChatMemberLeftEvent)(nil),
		(*chat.ChatMessageDeletedEvent)(nil),
		(*chat.ChatMutedEvent)(nil),
		(*chat.ChatUnmutedEvent)(nil),
		(*chat.ChatKickedEvent)(nil),
		(*chat.ChatBannedEvent)(nil),
		(*chat.ChatChannelUpdatedEvent)(nil),
		(*chat.ChatChannelGoneEvent)(nil),
		(*chat.ChatMemberRoleChangedEvent)(nil),
		(*chat.ChatRateLimitedEvent)(nil),
		(*chat.ChatChannelsHydratedEvent)(nil),
	} {
		elem := reflect.TypeOf(sample).Elem()
		id := mmokit.TypeIDOf(elem)
		if id == 0 {
			t.Errorf("typeID for %s is zero", elem.String())
			continue
		}
		got, ok := p.Wire().ServerEventType(id)
		if !ok {
			t.Errorf("typeID %#x for %s not found in server-event registry", id, elem.String())
			continue
		}
		if got != elem {
			t.Errorf("typeID %#x maps to %s, want %s", id, got.String(), elem.String())
		}
	}
}
