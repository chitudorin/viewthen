package takeout

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseSubscriptionsCSV_StandardBOMCRLFQuotedAndDedup(t *testing.T) {
	id1 := "UC_x5XG1OV2P6uZZ5FSM9Ttw"
	id2 := "UCBJycsmduvYEL83R_U4JriQ"
	id3 := "UC2C_jShtL725hvbm1arSV9w"

	csvBody := "\xef\xbb\xbf" +
		"Channel Id,Channel Url,Channel Title\r\n" +
		id1 + ",http://www.youtube.com/channel/" + id1 + ",\"Google, Developers\"\r\n" +
		id2 + ",https://www.youtube.com/channel/" + id2 + ",\"Marques \"\"MKBHD\"\" Brownlee\"\r\n" +
		id1 + ",http://www.youtube.com/channel/" + id1 + ",Google Developers Duplicate\r\n" +
		",https://www.youtube.com/channel/" + id3 + "?sub_confirmation=1,CGP Grey\r\n"

	res, err := ParseSubscriptionsCSV(strings.NewReader(csvBody))
	if err != nil {
		t.Fatalf("ParseSubscriptionsCSV failed: %v", err)
	}
	if res.TotalRows != 4 || res.InvalidRows != 0 || res.DuplicateRows != 1 {
		t.Fatalf("unexpected row counts: %+v", res)
	}
	if len(res.Channels) != 3 {
		t.Fatalf("len(Channels) = %d, want 3", len(res.Channels))
	}
	if res.Channels[0].ID != id1 || res.Channels[0].Title != "Google, Developers" {
		t.Fatalf("channel[0] = %+v", res.Channels[0])
	}
	if res.Channels[1].ID != id2 || res.Channels[1].Title != `Marques "MKBHD" Brownlee` {
		t.Fatalf("channel[1] = %+v", res.Channels[1])
	}
	if res.Channels[2].ID != id3 || res.Channels[2].Title != "CGP Grey" {
		t.Fatalf("channel[2] = %+v", res.Channels[2])
	}
}

func TestParseSubscriptionsCSV_HeaderlessAndURLFallback(t *testing.T) {
	id1 := "UC_x5XG1OV2P6uZZ5FSM9Ttw"
	id2 := "UCBJycsmduvYEL83R_U4JriQ"
	id3 := "UC2C_jShtL725hvbm1arSV9w"

	csvBody := strings.Join([]string{
		id1 + ",http://www.youtube.com/channel/" + id1 + ",Channel One",
		"https://www.youtube.com/channel/" + id2 + "/videos,Channel Two",
		id3,
	}, "\n")

	res, err := ParseSubscriptionsCSV(strings.NewReader(csvBody))
	if err != nil {
		t.Fatalf("ParseSubscriptionsCSV failed: %v", err)
	}
	if len(res.Channels) != 3 {
		t.Fatalf("len(Channels) = %d, want 3 (%+v)", len(res.Channels), res.Channels)
	}
	if res.Channels[0] != (Channel{ID: id1, Title: "Channel One"}) {
		t.Fatalf("channel[0] = %+v", res.Channels[0])
	}
	if res.Channels[1] != (Channel{ID: id2, Title: "Channel Two"}) {
		t.Fatalf("channel[1] = %+v", res.Channels[1])
	}
	if res.Channels[2] != (Channel{ID: id3, Title: ""}) {
		t.Fatalf("channel[2] = %+v", res.Channels[2])
	}
}

func TestParseSubscriptionsCSV_MalformedRowsSkipped(t *testing.T) {
	idValid := "UC_x5XG1OV2P6uZZ5FSM9Ttw"

	csvBody := strings.Join([]string{
		"Channel Title,Channel Url,Channel Id",
		"Bad ID,https://www.youtube.com/@handle,not-a-uc-id",
		"Short ID,https://www.youtube.com/channel/UC123,UC123",
		"Wrong Prefix,https://www.youtube.com/channel/AB_x5XG1OV2P6uZZ5FSM9Ttw,AB_x5XG1OV2P6uZZ5FSM9Ttw",
		"Valid Channel,https://www.youtube.com/channel/" + idValid + "," + idValid,
		"",
	}, "\n")

	res, err := ParseSubscriptionsCSV(strings.NewReader(csvBody))
	if err != nil {
		t.Fatalf("ParseSubscriptionsCSV failed: %v", err)
	}
	if res.TotalRows != 4 || res.InvalidRows != 3 {
		t.Fatalf("unexpected row metrics: %+v", res)
	}
	if len(res.Channels) != 1 || res.Channels[0].ID != idValid || res.Channels[0].Title != "Valid Channel" {
		t.Fatalf("unexpected channels: %+v", res.Channels)
	}
}

func TestParseSubscriptionsCSV_ByteAndRowLimits(t *testing.T) {
	t.Run("rejects input exceeding 2 MiB", func(t *testing.T) {
		oversized := bytes.Repeat([]byte("a"), MaxInputBytes+1)
		_, err := ParseSubscriptionsCSV(bytes.NewReader(oversized))
		if !errors.Is(err, ErrInputTooLarge) {
			t.Fatalf("err = %v, want ErrInputTooLarge", err)
		}
	})

	t.Run("accepts 5000 rows and rejects 5001 rows", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("Channel Id,Channel Url,Channel Title\n")
		for i := 0; i < MaxRows; i++ {
			id := fmt.Sprintf("UC%022d", i)
			b.WriteString(id + ",,Ch\n")
		}
		res, err := ParseSubscriptionsCSV(strings.NewReader(b.String()))
		if err != nil {
			t.Fatalf("5000 rows failed: %v", err)
		}
		if len(res.Channels) != MaxRows {
			t.Fatalf("len(Channels) = %d, want %d", len(res.Channels), MaxRows)
		}

		b.WriteString(fmt.Sprintf("UC%022d,,Extra\n", MaxRows))
		_, err = ParseSubscriptionsCSV(strings.NewReader(b.String()))
		if !errors.Is(err, ErrTooManyRows) {
			t.Fatalf("5001 rows err = %v, want ErrTooManyRows", err)
		}
	})
}
