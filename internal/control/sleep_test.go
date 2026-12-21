package control

import "testing"

func TestDecodeSleepRequestValidation(t *testing.T) {
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for empty sleep.set, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":15,"endOfEpisode":true}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for both minutes and endOfEpisode, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":0}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for minutes=0, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":1441}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for minutes=1441, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":15,"expectedSessionId":1}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for expectedSessionId with minutes, got %v", err)
	}
	if _, err := DecodeSleepRequest("sleep.set", []byte(`{"endOfEpisode":true,"expectedSessionId":0}`)); ErrorCode(err) != CodeInvalidArgument {
		t.Fatalf("expected invalid_argument for expectedSessionId=0, got %v", err)
	}
	got, err := DecodeSleepRequest("sleep.set", []byte(`{"minutes":45}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := got.(*SleepSetParams); p.Minutes == nil || *p.Minutes != 45 {
		t.Fatalf("unexpected sleep.set params: %+v", p)
	}
	got, err = DecodeSleepRequest("sleep.cancel", []byte(`{"expectedGeneration":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := got.(*SleepCancelParams); p.ExpectedGeneration == nil || *p.ExpectedGeneration != 3 {
		t.Fatalf("unexpected sleep.cancel params: %+v", p)
	}
}
