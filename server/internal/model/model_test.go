package model

import "testing"

func TestDeriveActivePath(t *testing.T) {
	cases := []struct {
		name   string
		events []TimingEvent
		want   string
		wantOK bool
	}{
		{
			name:   "empty",
			events: nil,
			wantOK: false,
		},
		{
			name: "single activation",
			events: []TimingEvent{
				{Seq: 1, Path: "open/a", EventType: EventActivated},
			},
			want:   "open/a",
			wantOK: true,
		},
		{
			name: "switch via deactivated then activated",
			events: []TimingEvent{
				{Seq: 1, Path: "open/a", EventType: EventActivated},
				{Seq: 2, Path: "open/a", EventType: EventDeactivated},
				{Seq: 3, Path: "agenda/b", EventType: EventActivated},
			},
			want:   "agenda/b",
			wantOK: true,
		},
		{
			name: "completing non-active item keeps active item",
			events: []TimingEvent{
				{Seq: 1, Path: "open/a", EventType: EventActivated},
				{Seq: 2, Path: "agenda/b", EventType: EventActivated},
				{Seq: 3, Path: "open/a", EventType: EventCompleted},
			},
			want:   "agenda/b",
			wantOK: true,
		},
		{
			name: "completing active item clears activePath",
			events: []TimingEvent{
				{Seq: 1, Path: "open/a", EventType: EventActivated},
				{Seq: 2, Path: "open/a", EventType: EventCompleted},
			},
			wantOK: false,
		},
		{
			name: "uncompleted does not reactivate",
			events: []TimingEvent{
				{Seq: 1, Path: "open/a", EventType: EventActivated},
				{Seq: 2, Path: "open/a", EventType: EventCompleted},
				{Seq: 3, Path: "open/a", EventType: EventUncompleted},
			},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := DeriveActivePath(tc.events)
			if tc.wantOK {
				if got == nil || *got != tc.want {
					t.Fatalf("DeriveActivePath = %v, want %q", got, tc.want)
				}
				return
			}
			if got != nil {
				t.Fatalf("DeriveActivePath = %q, want nil", *got)
			}
		})
	}
}
