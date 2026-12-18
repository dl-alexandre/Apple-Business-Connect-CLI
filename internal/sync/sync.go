// Package sync provides bulk import/sync capabilities for locations.
// It supports CSV and JSON file formats and provides dry-run capabilities.
package sync

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gocarina/gocsv"

	"github.com/dl-alexandre/abc/internal/api"
	"github.com/dl-alexandre/abc/internal/validate"
)

// FileFormat represents the supported file formats
type FileFormat string

const (
	FormatCSV  FileFormat = "csv"
	FormatJSON FileFormat = "json"
)

// LocationRecord represents a location as defined in import files
type LocationRecord struct {
	PartnerID      string `csv:"partner_id" json:"partner_id"`
	Name           string `csv:"name" json:"name"`
	Street         string `csv:"street" json:"street"`
	City           string `csv:"city" json:"city"`
	Region         string `csv:"region" json:"region"`
	PostalCode     string `csv:"postal_code" json:"postal_code"`
	Country        string `csv:"country" json:"country"`
	Phone          string `csv:"phone" json:"phone"`
	Category       string `csv:"category" json:"category"`
	Latitude       string `csv:"latitude" json:"latitude"`
	Longitude      string `csv:"longitude" json:"longitude"`
	HoursMonday    string `csv:"hours_monday" json:"hours_monday"`
	HoursTuesday   string `csv:"hours_tuesday" json:"hours_tuesday"`
	HoursWednesday string `csv:"hours_wednesday" json:"hours_wednesday"`
	HoursThursday  string `csv:"hours_thursday" json:"hours_thursday"`
	HoursFriday    string `csv:"hours_friday" json:"hours_friday"`
	HoursSaturday  string `csv:"hours_saturday" json:"hours_saturday"`
	HoursSunday    string `csv:"hours_sunday" json:"hours_sunday"`
}

// ToValidateRecord converts to a validation record
func (r LocationRecord) ToValidateRecord() validate.LocationRecord {
	return validate.LocationRecord{
		PartnerID:  r.PartnerID,
		Name:       r.Name,
		Street:     r.Street,
		City:       r.City,
		Region:     r.Region,
		PostalCode: r.PostalCode,
		Country:    r.Country,
		Phone:      r.Phone,
		Category:   r.Category,
		Latitude:   r.Latitude,
		Longitude:  r.Longitude,
	}
}

// RequiredFields are mandatory for import
type RequiredFields struct {
	Name       bool
	Street     bool
	City       bool
	Region     bool
	PostalCode bool
	Country    bool
}

// ChangeType represents the type of change detected
type ChangeType string

const (
	ChangeCreate ChangeType = "CREATE"
	ChangeUpdate ChangeType = "UPDATE"
	ChangeDelete ChangeType = "DELETE"
	ChangeNoOp   ChangeType = "NO_CHANGE"
)

// LocationChange represents a single change operation
type LocationChange struct {
	Type           ChangeType      `json:"type"`
	PartnerID      string          `json:"partner_id,omitempty"`
	LocalLocation  *LocationRecord `json:"local,omitempty"`
	RemoteLocation *api.Location   `json:"remote,omitempty"`
	Differences    []string        `json:"differences,omitempty"`
}

// SyncResult holds the complete sync operation results
type SyncResult struct {
	ToCreate int              `json:"to_create"`
	ToUpdate int              `json:"to_update"`
	ToDelete int              `json:"to_delete"`
	NoChange int              `json:"no_change"`
	Changes  []LocationChange `json:"changes"`
	Errors   []string         `json:"errors,omitempty"`
}

// Parser handles file parsing
type Parser struct {
	format FileFormat
}

// NewParser creates a new parser for the given file
func NewParser(filename string) (*Parser, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".csv":
		return &Parser{format: FormatCSV}, nil
	case ".json":
		return &Parser{format: FormatJSON}, nil
	default:
		return nil, fmt.Errorf("unsupported file format: %s (supported: .csv, .json)", ext)
	}
}

type LocationLister interface {
	ListLocations(context.Context, string, int, string) (*api.LocationsResponse, error)
}

// FetchAllLocations walks every page in the account inventory. It rejects repeated
// page tokens so a malformed API response cannot loop forever or produce a partial diff.
func FetchAllLocations(ctx context.Context, client LocationLister, companyID string, pageSize int) ([]api.Location, error) {
	if pageSize <= 0 {
		pageSize = 100
	}
	var locations []api.Location
	seenTokens := make(map[string]bool)
	pageToken := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		response, err := client.ListLocations(ctx, companyID, pageSize, pageToken)
		if err != nil {
			return nil, err
		}
		if response == nil {
			return nil, errors.New("API returned an empty locations response")
		}
		locations = append(locations, response.Locations...)
		pageToken = strings.TrimSpace(response.NextPageToken)
		if pageToken == "" {
			return locations, nil
		}
		if seenTokens[pageToken] {
			return nil, fmt.Errorf("API repeated location page token %q", pageToken)
		}
		seenTokens[pageToken] = true
	}
}

// Parse reads and parses the file into location records
func (p *Parser) Parse(filename string) ([]LocationRecord, error) {
	// Sanitize filename to prevent path traversal (gosec G304)
	cleanPath := filepath.Clean(filename)
	if strings.Contains(cleanPath, "..") {
		return nil, fmt.Errorf("invalid filename: path traversal detected")
	}

	file, err := os.Open(cleanPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = fmt.Errorf("failed to close file: %w", closeErr)
		}
	}()

	switch p.format {
	case FormatCSV:
		return p.parseCSV(file)
	case FormatJSON:
		return p.parseJSON(file)
	default:
		return nil, fmt.Errorf("unknown format: %s", p.format)
	}
}

// parseCSV parses CSV format
func (p *Parser) parseCSV(file *os.File) ([]LocationRecord, error) {
	// Read first line to check headers
	reader := csv.NewReader(file)
	headers, err := reader.Read()
	if err != nil {
		return nil, fmt.Errorf("failed to read CSV headers: %w", err)
	}

	// Validate required headers
	if err := validateHeaders(headers); err != nil {
		return nil, err
	}

	// Reset file pointer
	if _, err := file.Seek(0, 0); err != nil {
		return nil, fmt.Errorf("failed to reset file: %w", err)
	}

	var records []LocationRecord
	if err := gocsv.UnmarshalFile(file, &records); err != nil {
		return nil, fmt.Errorf("failed to parse CSV: %w", err)
	}

	return records, nil
}

// parseJSON parses JSON format
func (p *Parser) parseJSON(file *os.File) ([]LocationRecord, error) {
	var records []LocationRecord
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&records); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}
	return records, nil
}

// validateHeaders checks if required headers are present
func validateHeaders(headers []string) error {
	required := []string{"name", "street", "city", "region", "postal_code", "country"}
	headerMap := make(map[string]bool)
	for _, h := range headers {
		headerMap[strings.ToLower(strings.TrimSpace(h))] = true
	}

	var missing []string
	for _, req := range required {
		if !headerMap[req] {
			missing = append(missing, req)
		}
	}

	if len(missing) > 0 {
		return fmt.Errorf("missing required headers: %s", strings.Join(missing, ", "))
	}

	return nil
}

// ValidateRecords checks required fields and schedule format.
func ValidateRecords(records []LocationRecord) []error {
	var errs []error
	for i, record := range records {
		if record.Name == "" {
			errs = append(errs, fmt.Errorf("record %d: name is required", i+1))
		}
		if record.Street == "" {
			errs = append(errs, fmt.Errorf("record %d: street is required", i+1))
		}
		if record.City == "" {
			errs = append(errs, fmt.Errorf("record %d: city is required", i+1))
		}
		if record.Region == "" {
			errs = append(errs, fmt.Errorf("record %d: region is required", i+1))
		}
		if record.PostalCode == "" {
			errs = append(errs, fmt.Errorf("record %d: postal_code is required", i+1))
		}
		if record.Country == "" {
			errs = append(errs, fmt.Errorf("record %d: country is required", i+1))
		}
	}
	return append(errs, ValidateHours(records)...)
}

// ValidateHours checks optional weekday schedules before they are converted to API data.
func ValidateHours(records []LocationRecord) []error {
	var errs []error
	for i, record := range records {
		for _, day := range []struct {
			field string
			value string
		}{
			{"hours_monday", record.HoursMonday},
			{"hours_tuesday", record.HoursTuesday},
			{"hours_wednesday", record.HoursWednesday},
			{"hours_thursday", record.HoursThursday},
			{"hours_friday", record.HoursFriday},
			{"hours_saturday", record.HoursSaturday},
			{"hours_sunday", record.HoursSunday},
		} {
			if strings.TrimSpace(day.value) != "" && parseHoursField(day.value) == nil {
				errs = append(errs, fmt.Errorf("record %d: %s must use HH:MM-HH:MM ranges separated by semicolons", i+1, day.field))
			}
		}
	}
	return errs
}

// ToAPILocation converts a LocationRecord to api.Location
func (r *LocationRecord) ToAPILocation() *api.Location {
	loc := &api.Location{
		PartnersLocationID: strings.TrimSpace(r.PartnerID),
		LocationName:       api.LocalizedString{Default: strings.TrimSpace(r.Name)},
		PrimaryAddress: api.Address{
			StreetAddress: strings.TrimSpace(r.Street),
			Locality:      strings.TrimSpace(r.City),
			Region:        strings.TrimSpace(r.Region),
			PostalCode:    strings.TrimSpace(r.PostalCode),
			Country:       strings.TrimSpace(r.Country),
		},
	}

	if phone := strings.TrimSpace(r.Phone); phone != "" {
		loc.PhoneNumber = phone
	}

	if category := strings.TrimSpace(r.Category); category != "" {
		loc.Categories = []string{category}
	}
	if latitude, err := strconv.ParseFloat(strings.TrimSpace(r.Latitude), 64); err == nil {
		if longitude, err := strconv.ParseFloat(strings.TrimSpace(r.Longitude), 64); err == nil {
			loc.GeoPoint = &api.GeoPoint{Latitude: latitude, Longitude: longitude}
		}
	}
	if hasHoursInput(r) {
		loc.Hours = &api.BusinessHours{
			Monday:    parseHoursField(r.HoursMonday),
			Tuesday:   parseHoursField(r.HoursTuesday),
			Wednesday: parseHoursField(r.HoursWednesday),
			Thursday:  parseHoursField(r.HoursThursday),
			Friday:    parseHoursField(r.HoursFriday),
			Saturday:  parseHoursField(r.HoursSaturday),
			Sunday:    parseHoursField(r.HoursSunday),
		}
	}

	return loc
}

// parseHoursField accepts one or more HH:MM-HH:MM ranges separated by semicolons.
// Invalid ranges are omitted here and reported by ValidateRecords before applying changes.
func parseHoursField(value string) []api.Hours {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}

	var hours []api.Hours
	for _, item := range strings.Split(value, ";") {
		parts := strings.SplitN(strings.TrimSpace(item), "-", 2)
		if len(parts) != 2 || !validClockRange(parts[0], parts[1]) {
			return nil
		}
		hours = append(hours, api.Hours{Start: strings.TrimSpace(parts[0]), End: strings.TrimSpace(parts[1])})
	}
	return hours
}

func hasHoursInput(record *LocationRecord) bool {
	return strings.TrimSpace(record.HoursMonday) != "" || strings.TrimSpace(record.HoursTuesday) != "" || strings.TrimSpace(record.HoursWednesday) != "" ||
		strings.TrimSpace(record.HoursThursday) != "" || strings.TrimSpace(record.HoursFriday) != "" || strings.TrimSpace(record.HoursSaturday) != "" || strings.TrimSpace(record.HoursSunday) != ""
}

func validClockRange(start, end string) bool {
	startMinutes, ok := clockMinutes(start, false)
	if !ok {
		return false
	}
	endMinutes, ok := clockMinutes(end, true)
	return ok && endMinutes > startMinutes
}

func clockMinutes(value string, allow24 bool) (int, bool) {
	value = strings.TrimSpace(value)
	if len(value) != 5 || value[2] != ':' {
		return 0, false
	}
	parts := strings.Split(value, ":")
	hour, errHour := strconv.Atoi(parts[0])
	minute, errMinute := strconv.Atoi(parts[1])
	if errHour != nil || errMinute != nil || minute < 0 || minute > 59 {
		return 0, false
	}
	if allow24 && hour == 24 && minute == 0 {
		return 24 * 60, true
	}
	if hour < 0 || hour > 23 {
		return 0, false
	}
	return hour*60 + minute, true
}

// DiffEngine compares local records with remote locations
type DiffEngine struct {
	localRecords    []LocationRecord
	remoteLocations []api.Location
}

// NewDiffEngine creates a new diff engine
func NewDiffEngine(local []LocationRecord, remote []api.Location) *DiffEngine {
	return &DiffEngine{
		localRecords:    local,
		remoteLocations: remote,
	}
}

// Compare performs the diff operation
func (d *DiffEngine) Compare() *SyncResult {
	return d.CompareWithPrune(false)
}

// CompareWithPrune reconciles each local record against the remote inventory.
// Partner IDs take precedence so address edits update an existing location. When
// no partner ID is present, a normalized postal address is used as the fallback.
// Remote-only locations are proposed for deletion only when prune is explicitly set.
func (d *DiffEngine) CompareWithPrune(prune bool) *SyncResult {
	result := &SyncResult{
		Changes: make([]LocationChange, 0, len(d.localRecords)),
	}

	remoteByPartnerID := make(map[string][]int)
	remoteByAddress := make(map[string][]int)
	for i := range d.remoteLocations {
		loc := &d.remoteLocations[i]
		if id := normalizedPartnerID(loc.PartnersLocationID); id != "" {
			remoteByPartnerID[id] = append(remoteByPartnerID[id], i)
		}
		if address := locationAddressKey(loc.PrimaryAddress); address != "" {
			remoteByAddress[address] = append(remoteByAddress[address], i)
		}
	}

	localIDCounts := make(map[string]int)
	for _, rec := range d.localRecords {
		if id := normalizedPartnerID(rec.PartnerID); id != "" {
			localIDCounts[id]++
		}
	}
	for id, indexes := range remoteByPartnerID {
		if len(indexes) > 1 {
			result.Errors = append(result.Errors, fmt.Sprintf("remote inventory contains %d locations with duplicate partnersLocationId %q", len(indexes), id))
		}
	}
	for id, count := range localIDCounts {
		if count > 1 {
			result.Errors = append(result.Errors, fmt.Sprintf("input contains %d records with duplicate partner_id %q", count, id))
		}
	}

	matched := make(map[int]bool)
	seenLocalKeys := make(map[string]bool)

	for _, local := range d.localRecords {
		partnerID := normalizedPartnerID(local.PartnerID)
		addressKey := recordAddressKey(&local)
		identityKey := partnerID
		if identityKey == "" {
			identityKey = addressKey
		}
		if identityKey == "" {
			result.Errors = append(result.Errors, "input contains a record without a usable partner_id or address")
			continue
		}
		if seenLocalKeys[identityKey] {
			// Duplicate identities have already been reported above when partner IDs
			// are present. Address-only duplicates are reported here.
			if partnerID == "" {
				result.Errors = append(result.Errors, fmt.Sprintf("input contains duplicate address identity %q", identityKey))
			}
			continue
		}
		seenLocalKeys[identityKey] = true

		remoteIndex, found, matchErr := findRemoteMatch(local, partnerID, addressKey, remoteByPartnerID, remoteByAddress, matched, d.remoteLocations)
		if matchErr != "" {
			result.Errors = append(result.Errors, matchErr)
			continue
		}
		key := normalizedPartnerID(local.PartnerID)

		if found {
			remote := d.remoteLocations[remoteIndex]
			matched[remoteIndex] = true
			diffs := compareLocations(&local, &remote)
			if len(diffs) > 0 {
				result.ToUpdate++
				result.Changes = append(result.Changes, LocationChange{
					Type:           ChangeUpdate,
					PartnerID:      key,
					LocalLocation:  &local,
					RemoteLocation: &remote,
					Differences:    diffs,
				})
			} else {
				result.NoChange++
				result.Changes = append(result.Changes, LocationChange{
					Type:           ChangeNoOp,
					PartnerID:      key,
					LocalLocation:  &local,
					RemoteLocation: &remote,
				})
			}
		} else {
			result.ToCreate++
			result.Changes = append(result.Changes, LocationChange{
				Type:          ChangeCreate,
				PartnerID:     key,
				LocalLocation: &local,
			})
		}
	}

	if prune {
		for i := range d.remoteLocations {
			if matched[i] {
				continue
			}
			remote := d.remoteLocations[i]
			result.ToDelete++
			result.Changes = append(result.Changes, LocationChange{
				Type:           ChangeDelete,
				PartnerID:      remote.PartnersLocationID,
				RemoteLocation: &remote,
			})
		}
	}

	return result
}

func findRemoteMatch(local LocationRecord, partnerID, addressKey string, remoteByPartnerID, remoteByAddress map[string][]int, matched map[int]bool, remote []api.Location) (int, bool, string) {
	if partnerID != "" {
		indexes := remoteByPartnerID[partnerID]
		if len(indexes) > 1 {
			return 0, false, fmt.Sprintf("remote inventory has ambiguous matches for partner_id %q", local.PartnerID)
		}
		if len(indexes) == 1 {
			if matched[indexes[0]] {
				return 0, false, fmt.Sprintf("multiple input records resolve to remote location %q", local.PartnerID)
			}
			return indexes[0], true, ""
		}
	}

	indexes := remoteByAddress[addressKey]
	if len(indexes) > 1 {
		return 0, false, fmt.Sprintf("address for partner_id %q matches %d remote locations", local.PartnerID, len(indexes))
	}
	if len(indexes) == 0 {
		return 0, false, ""
	}
	index := indexes[0]
	if matched[index] {
		return 0, false, fmt.Sprintf("multiple input records resolve to remote location %q", remote[index].ID)
	}
	remoteID := normalizedPartnerID(remote[index].PartnersLocationID)
	if remoteID != "" && partnerID != "" && remoteID != partnerID {
		return 0, false, fmt.Sprintf("address for partner_id %q already belongs to remote partnersLocationId %q", local.PartnerID, remote[index].PartnersLocationID)
	}
	return index, true, ""
}

func normalizedPartnerID(value string) string {
	return strings.TrimSpace(value)
}

func normalizeAddressPart(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(value)), " "))
}

func locationAddressKey(address api.Address) string {
	parts := []string{
		normalizeAddressPart(address.StreetAddress),
		normalizeAddressPart(address.Locality),
		normalizeAddressPart(address.Region),
		normalizeAddressPart(address.PostalCode),
		normalizeAddressPart(address.Country),
	}
	for _, part := range parts {
		if part == "" {
			return ""
		}
	}
	return strings.Join(parts, "\x00")
}

func recordAddressKey(record *LocationRecord) string {
	return locationAddressKey(api.Address{
		StreetAddress: record.Street,
		Locality:      record.City,
		Region:        record.Region,
		PostalCode:    record.PostalCode,
		Country:       record.Country,
	})
}

// compareLocations compares local and remote locations and returns differences
func compareLocations(local *LocationRecord, remote *api.Location) []string {
	var diffs []string
	remoteHours := api.BusinessHours{}
	if remote.Hours != nil {
		remoteHours = *remote.Hours
	}

	if strings.TrimSpace(local.Name) != strings.TrimSpace(remote.LocationName.Default) {
		diffs = append(diffs, fmt.Sprintf("name: '%s' -> '%s'", remote.LocationName.Default, strings.TrimSpace(local.Name)))
	}

	if strings.TrimSpace(local.Phone) != "" && strings.TrimSpace(local.Phone) != strings.TrimSpace(remote.PhoneNumber) {
		diffs = append(diffs, fmt.Sprintf("phone: '%s' -> '%s'", remote.PhoneNumber, strings.TrimSpace(local.Phone)))
	}

	// Compare address fields
	if normalizeAddressPart(local.Street) != normalizeAddressPart(remote.PrimaryAddress.StreetAddress) {
		diffs = append(diffs, fmt.Sprintf("street: '%s' -> '%s'", remote.PrimaryAddress.StreetAddress, local.Street))
	}
	if normalizeAddressPart(local.City) != normalizeAddressPart(remote.PrimaryAddress.Locality) {
		diffs = append(diffs, fmt.Sprintf("city: '%s' -> '%s'", remote.PrimaryAddress.Locality, local.City))
	}
	if normalizeAddressPart(local.Region) != normalizeAddressPart(remote.PrimaryAddress.Region) {
		diffs = append(diffs, fmt.Sprintf("region: '%s' -> '%s'", remote.PrimaryAddress.Region, local.Region))
	}
	if normalizeAddressPart(local.PostalCode) != normalizeAddressPart(remote.PrimaryAddress.PostalCode) {
		diffs = append(diffs, fmt.Sprintf("postal_code: '%s' -> '%s'", remote.PrimaryAddress.PostalCode, local.PostalCode))
	}
	if normalizeAddressPart(local.Country) != normalizeAddressPart(remote.PrimaryAddress.Country) {
		diffs = append(diffs, fmt.Sprintf("country: '%s' -> '%s'", remote.PrimaryAddress.Country, local.Country))
	}
	if strings.TrimSpace(local.Category) != "" && !reflect.DeepEqual(normalizedStrings(strings.TrimSpace(local.Category)), normalizedStrings(strings.Join(remote.Categories, ","))) {
		diffs = append(diffs, fmt.Sprintf("category: '%s' -> '%s'", strings.Join(remote.Categories, ","), strings.TrimSpace(local.Category)))
	}
	if local.Latitude != "" && local.Longitude != "" {
		lat, latErr := strconv.ParseFloat(strings.TrimSpace(local.Latitude), 64)
		lon, lonErr := strconv.ParseFloat(strings.TrimSpace(local.Longitude), 64)
		remoteLat, remoteLon := 0.0, 0.0
		if remote.GeoPoint != nil {
			remoteLat, remoteLon = remote.GeoPoint.Latitude, remote.GeoPoint.Longitude
		}
		if latErr == nil && lonErr == nil && (lat != remoteLat || lon != remoteLon) {
			diffs = append(diffs, fmt.Sprintf("coordinates: '%g,%g' -> '%g,%g'", remoteLat, remoteLon, lat, lon))
		}
	}
	for _, day := range []struct {
		name   string
		local  string
		remote []api.Hours
	}{
		{"monday", local.HoursMonday, remoteHours.Monday},
		{"tuesday", local.HoursTuesday, remoteHours.Tuesday},
		{"wednesday", local.HoursWednesday, remoteHours.Wednesday},
		{"thursday", local.HoursThursday, remoteHours.Thursday},
		{"friday", local.HoursFriday, remoteHours.Friday},
		{"saturday", local.HoursSaturday, remoteHours.Saturday},
		{"sunday", local.HoursSunday, remoteHours.Sunday},
	} {
		if strings.TrimSpace(day.local) == "" {
			continue
		}
		parsed := parseHoursField(day.local)
		if !reflect.DeepEqual(parsed, day.remote) {
			diffs = append(diffs, fmt.Sprintf("hours_%s: %v -> %s", day.name, day.remote, day.local))
		}
	}

	return diffs
}

func normalizedStrings(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return []string{normalizeAddressPart(value)}
}

// HasErrors returns true if there are validation errors
func (r *SyncResult) HasErrors() bool {
	return len(r.Errors) > 0
}

// Summary returns a human-readable summary of the sync operation
func (r *SyncResult) Summary() string {
	return fmt.Sprintf("Summary: %d to create, %d to update, %d to delete, %d unchanged, %d errors",
		r.ToCreate, r.ToUpdate, r.ToDelete, r.NoChange, len(r.Errors))
}

// PrintChanges outputs the changes in a formatted way
func (r *SyncResult) PrintChanges() {
	_ = r.WriteChanges(os.Stdout, "table")
}

// WriteChanges writes a human-readable, Markdown, or JSON change preview.
func (r *SyncResult) WriteChanges(w io.Writer, format string) error {
	if format == "json" {
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		return encoder.Encode(r)
	}
	if format == "markdown" {
		if _, err := fmt.Fprintln(w, "| Change | Partner ID | Location | Details |\n| --- | --- | --- | --- |"); err != nil {
			return err
		}
		for _, change := range r.Changes {
			name := changeName(change)
			if _, err := fmt.Fprintf(w, "| %s | %s | %s | %s |\n", change.Type, change.PartnerID, name, strings.Join(change.Differences, "; ")); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintf(w, "\n%s\n", r.Summary())
		return err
	}

	if r.ToCreate > 0 {
		if _, err := fmt.Fprintf(w, "\n[NEW] %d location(s) to be created:\n", r.ToCreate); err != nil {
			return err
		}
		for _, change := range r.Changes {
			if change.Type == ChangeCreate {
				if _, err := fmt.Fprintf(w, "  + %s (%s, %s)\n",
					change.LocalLocation.Name,
					change.LocalLocation.City,
					change.LocalLocation.Region); err != nil {
					return err
				}
			}
		}
	}

	if r.ToUpdate > 0 {
		if _, err := fmt.Fprintf(w, "\n[UPDATE] %d location(s) to be updated:\n", r.ToUpdate); err != nil {
			return err
		}
		for _, change := range r.Changes {
			if change.Type == ChangeUpdate {
				if _, err := fmt.Fprintf(w, "  ~ %s:\n", change.LocalLocation.Name); err != nil {
					return err
				}
				for _, diff := range change.Differences {
					if _, err := fmt.Fprintf(w, "    - %s\n", diff); err != nil {
						return err
					}
				}
			}
		}
	}

	if r.ToDelete > 0 {
		if _, err := fmt.Fprintf(w, "\n[DELETE] %d remote-only location(s) to be deleted:\n", r.ToDelete); err != nil {
			return err
		}
		for _, change := range r.Changes {
			if change.Type == ChangeDelete {
				if _, err := fmt.Fprintf(w, "  - %s (%s)\n", changeName(change), change.PartnerID); err != nil {
					return err
				}
			}
		}
	}

	if r.NoChange > 0 {
		if _, err := fmt.Fprintf(w, "\n[UNCHANGED] %d location(s) unchanged\n", r.NoChange); err != nil {
			return err
		}
	}

	if len(r.Errors) > 0 {
		if _, err := fmt.Fprintf(w, "\n[ERRORS] %d error(s):\n", len(r.Errors)); err != nil {
			return err
		}
		for _, err := range r.Errors {
			if _, writeErr := fmt.Fprintf(w, "  ! %s\n", err); writeErr != nil {
				return writeErr
			}
		}
	}

	_, err := fmt.Fprintf(w, "\n%s\n", r.Summary())
	return err
}

func changeName(change LocationChange) string {
	if change.LocalLocation != nil {
		return change.LocalLocation.Name
	}
	if change.RemoteLocation != nil {
		return change.RemoteLocation.LocationName.Default
	}
	return ""
}

// ChangeName returns the location label associated with a change.
func ChangeName(change LocationChange) string {
	return changeName(change)
}

// IsEmpty checks if two locations are functionally identical
func IsEmpty(v interface{}) bool {
	if v == nil {
		return true
	}
	switch val := v.(type) {
	case string:
		return val == ""
	case []string:
		return len(val) == 0
	case api.Address:
		return reflect.DeepEqual(val, api.Address{})
	default:
		return false
	}
}

// WorkerPool manages concurrent API operations with rate limiting
type WorkerPool struct {
	workers     int
	semaphore   chan struct{}
	results     chan WorkerResult
	wg          sync.WaitGroup
	rateMu      sync.Mutex
	nextRequest time.Time
}

// WorkerResult represents the result of a single worker operation
type WorkerResult struct {
	Change LocationChange
	Error  error
}

// NewWorkerPool creates a new worker pool with the specified number of workers
func NewWorkerPool(workers int) *WorkerPool {
	if workers <= 0 {
		workers = 5 // Default: 5 concurrent workers
	}
	return &WorkerPool{
		workers:   workers,
		semaphore: make(chan struct{}, workers),
		results:   make(chan WorkerResult, workers),
	}
}

// SyncOptions contains options for sync operations
type SyncOptions struct {
	Workers     int
	RateLimitMs int // Milliseconds between requests (0 = no delay)
}

// DefaultSyncOptions returns default sync options
func DefaultSyncOptions() SyncOptions {
	return SyncOptions{
		Workers:     5,   // 5 concurrent workers
		RateLimitMs: 100, // 100ms between requests (10 req/sec max)
	}
}

// ExecuteSync performs the sync with rate limiting and concurrency control
// This is called from the CLI and handles the actual API operations
func ExecuteSync(ctx context.Context, client *api.Client, changes []LocationChange, opts SyncOptions, dryRun bool) (*SyncExecutionResult, error) {
	if dryRun {
		return &SyncExecutionResult{
			Applied: 0,
			Skipped: len(changes),
			Failed:  0,
			DryRun:  true,
		}, nil
	}

	pool := NewWorkerPool(opts.Workers)
	result := &SyncExecutionResult{
		Results: make([]WorkerResult, 0, len(changes)),
	}

	// Submit all work
	pool.wg.Add(len(changes))
	for _, change := range changes {
		go pool.executeChange(ctx, client, change, opts.RateLimitMs)
	}

	// Collect results
	go func() {
		pool.wg.Wait()
		close(pool.results)
	}()

	for res := range pool.results {
		result.Results = append(result.Results, res)
		if res.Error != nil {
			result.Failed++
		} else {
			result.Applied++
		}
	}

	return result, nil
}

func (p *WorkerPool) executeChange(ctx context.Context, client *api.Client, change LocationChange, rateLimitMs int) {
	defer p.wg.Done()

	if rateLimitMs > 0 {
		p.rateMu.Lock()
		requestAt := time.Now()
		if p.nextRequest.After(requestAt) {
			requestAt = p.nextRequest
		}
		wait := time.Until(requestAt)
		p.nextRequest = requestAt.Add(time.Duration(rateLimitMs) * time.Millisecond)
		p.rateMu.Unlock()
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				p.results <- WorkerResult{Change: change, Error: ctx.Err()}
				return
			}
		}
	}

	select {
	case p.semaphore <- struct{}{}:
		defer func() { <-p.semaphore }()
	case <-ctx.Done():
		p.results <- WorkerResult{Change: change, Error: ctx.Err()}
		return
	}

	var err error
	switch change.Type {
	case ChangeCreate:
		location := change.LocalLocation.ToAPILocation()
		_, err = client.CreateLocation(ctx, location)
	case ChangeUpdate:
		location := change.LocalLocation.ToAPILocation()
		_, err = client.UpdateLocation(ctx, change.RemoteLocation.ID, location)
	case ChangeDelete:
		if change.RemoteLocation == nil {
			err = fmt.Errorf("delete change has no remote location")
		} else {
			err = client.DeleteLocation(ctx, change.RemoteLocation.ID)
		}
	case ChangeNoOp:
		// No operation needed
	}

	p.results <- WorkerResult{
		Change: change,
		Error:  err,
	}
}

// SyncExecutionResult holds the results of executing a sync
type SyncExecutionResult struct {
	Applied int
	Skipped int
	Failed  int
	DryRun  bool
	Results []WorkerResult
}

// Summary returns a human-readable summary
func (r *SyncExecutionResult) Summary() string {
	if r.DryRun {
		return fmt.Sprintf("Dry-run: %d changes would be applied (no modifications made)", r.Skipped)
	}
	return fmt.Sprintf("Sync complete: %d applied, %d failed", r.Applied, r.Failed)
}
