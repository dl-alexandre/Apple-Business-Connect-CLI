package sync

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/dl-alexandre/abc/internal/api"
)

func TestParserAndReconcileFixtures(t *testing.T) {
	parser, err := NewParser("testdata/local_locations.csv")
	if err != nil {
		t.Fatal(err)
	}
	local, err := parser.Parse("testdata/local_locations.csv")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(local), 2; got != want {
		t.Fatalf("local fixture records = %d, want %d", got, want)
	}

	remoteBytes, err := os.ReadFile("testdata/remote_locations.json")
	if err != nil {
		t.Fatal(err)
	}
	var remote []api.Location
	if err := json.Unmarshal(remoteBytes, &remote); err != nil {
		t.Fatal(err)
	}

	result := NewDiffEngine(local, remote).CompareWithPrune(true)
	if result.HasErrors() {
		t.Fatalf("unexpected reconciliation errors: %v", result.Errors)
	}
	if result.ToCreate != 1 || result.ToUpdate != 1 || result.ToDelete != 1 || result.NoChange != 0 {
		t.Fatalf("unexpected diff counts: %+v", result)
	}
	if got := result.Changes[0].Type; got != ChangeUpdate {
		t.Fatalf("partner ID should match across address edits; first change = %s", got)
	}
	if !strings.Contains(strings.Join(result.Changes[0].Differences, " "), "street") {
		t.Fatalf("expected address change preview, got %#v", result.Changes[0].Differences)
	}
	if result.Changes[2].Type != ChangeDelete || result.Changes[2].RemoteLocation.ID != "apple-old" {
		t.Fatalf("expected remote-only delete proposal, got %+v", result.Changes[2])
	}
}

func TestCompareUsesNormalizedAddressFallbackAndPreservesBlankOptionals(t *testing.T) {
	local := []LocationRecord{{
		Name: "Same Store", Street: " 123  Main St ", City: "San Francisco", Region: "CA",
		PostalCode: "94105", Country: "us",
	}}
	remote := []api.Location{{
		ID: "loc-1", PartnersLocationID: "existing-id", LocationName: api.LocalizedString{Default: "Same Store"},
		PrimaryAddress: api.Address{StreetAddress: "123 Main St", Locality: "San Francisco", Region: "CA", PostalCode: "94105", Country: "US"},
		PhoneNumber:    "+1-415-555-0100", Categories: []string{"RETAIL"},
	}}

	result := NewDiffEngine(local, remote).Compare()
	if result.ToCreate != 0 || result.ToUpdate != 0 || result.NoChange != 1 {
		t.Fatalf("expected normalized address match and no-op, got %+v", result)
	}

	payload, err := json.Marshal(local[0].ToAPILocation())
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"phoneNumber", "categories", "geoPoint", "hours"} {
		if strings.Contains(string(payload), omitted) {
			t.Errorf("blank optional field %q should be omitted from update payload: %s", omitted, payload)
		}
	}
}

func TestCompareRejectsAmbiguousInputIdentities(t *testing.T) {
	local := []LocationRecord{
		{PartnerID: "DUP", Name: "A", Street: "1 Main", City: "Town", Region: "CA", PostalCode: "90000", Country: "US"},
		{PartnerID: "DUP", Name: "B", Street: "2 Main", City: "Town", Region: "CA", PostalCode: "90000", Country: "US"},
	}
	result := NewDiffEngine(local, nil).Compare()
	if !result.HasErrors() || !strings.Contains(strings.Join(result.Errors, " "), "duplicate partner_id") {
		t.Fatalf("expected duplicate partner ID error, got %+v", result)
	}
}

func TestValidateRecordsRejectsMalformedHours(t *testing.T) {
	record := LocationRecord{
		Name: "Store", Street: "123 Main Street", City: "Town", Region: "CA", PostalCode: "90000", Country: "US",
		HoursMonday: "09:00-25:00",
	}
	errors := ValidateRecords([]LocationRecord{record})
	if len(errors) != 1 || !strings.Contains(errors[0].Error(), "hours_monday") {
		t.Fatalf("expected invalid hours error, got %v", errors)
	}
}

func TestFetchAllLocationsWalksPagesAndRejectsTokenLoops(t *testing.T) {
	lister := &fakeLocationLister{responses: []*api.LocationsResponse{
		{Locations: []api.Location{{ID: "one"}}, NextPageToken: "next"},
		{Locations: []api.Location{{ID: "two"}}},
	}}
	locations, err := FetchAllLocations(context.Background(), lister, "company", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(locations) != 2 || lister.tokens[0] != "" || lister.tokens[1] != "next" {
		t.Fatalf("pagination failed: locations=%+v tokens=%v", locations, lister.tokens)
	}

	looping := &fakeLocationLister{responses: []*api.LocationsResponse{
		{NextPageToken: "same"}, {NextPageToken: "same"},
	}}
	if _, err := FetchAllLocations(context.Background(), looping, "", 100); err == nil {
		t.Fatal("expected repeated-token error")
	}
}

func TestFetchAllLocationsReturnsRequestErrors(t *testing.T) {
	wantErr := errors.New("offline")
	lister := &fakeLocationLister{err: wantErr}
	if _, err := FetchAllLocations(context.Background(), lister, "", 100); !errors.Is(err, wantErr) {
		t.Fatalf("FetchAllLocations() error = %v, want %v", err, wantErr)
	}
}

func TestWriteChangesProducesMachineReadableJSON(t *testing.T) {
	result := &SyncResult{ToDelete: 1, Changes: []LocationChange{{Type: ChangeDelete, PartnerID: "old", RemoteLocation: &api.Location{ID: "loc-old"}}}}
	var output strings.Builder
	if err := result.WriteChanges(&output, "json"); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(output.String()), &decoded); err != nil {
		t.Fatalf("invalid JSON preview: %v", err)
	}
	if decoded["to_delete"] != float64(1) {
		t.Fatalf("machine preview is missing delete count: %#v", decoded)
	}
}

func TestExecuteSyncDryRunDoesNotRequireAPIClient(t *testing.T) {
	result, err := ExecuteSync(context.Background(), nil, []LocationChange{{Type: ChangeDelete}}, DefaultSyncOptions(), true)
	if err != nil {
		t.Fatal(err)
	}
	if !result.DryRun || result.Applied != 0 || result.Skipped != 1 {
		t.Fatalf("unexpected dry-run execution result: %+v", result)
	}
}

type fakeLocationLister struct {
	responses []*api.LocationsResponse
	tokens    []string
	call      int
	err       error
}

func (f *fakeLocationLister) ListLocations(_ context.Context, _ string, _ int, token string) (*api.LocationsResponse, error) {
	f.tokens = append(f.tokens, token)
	if f.err != nil {
		return nil, f.err
	}
	if f.call >= len(f.responses) {
		return nil, errors.New("unexpected extra page request")
	}
	response := f.responses[f.call]
	f.call++
	return response, nil
}
