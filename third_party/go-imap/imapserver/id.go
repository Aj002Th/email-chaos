package imapserver

import (
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/internal/imapwire"
)

func (c *Conn) handleID(dec *imapwire.Decoder) error {
	if !dec.ExpectSP() {
		return dec.Err()
	}
	var data *imap.IDData
	if !dec.ExpectNIL() {
		data = &imap.IDData{}
		err := dec.ExpectList(func() error {
			var key, value string
			if !dec.String(&key) || !dec.SP() || !dec.String(&value) {
				return dec.Err()
			}
			switch strings.ToLower(key) {
			case "name":
				data.Name = value
			case "version":
				data.Version = value
			case "os":
				data.OS = value
			case "os-version":
				data.OSVersion = value
			case "vendor":
				data.Vendor = value
			case "support-url":
				data.SupportURL = value
			case "address":
				data.Address = value
			case "date":
				data.Date = value
			case "command":
				data.Command = value
			case "arguments":
				data.Arguments = value
			case "environment":
				data.Environment = value
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if !dec.ExpectCRLF() {
		return dec.Err()
	}
	sess, ok := c.session.(SessionID)
	if !ok {
		return nil
	}
	resp, err := sess.ID(data)
	if err != nil {
		return err
	}
	enc := newResponseEncoder(c)
	defer enc.end()
	enc.Atom("*").SP().Atom("ID").SP()
	if resp == nil {
		enc.NIL()
	} else {
		var pairs [][2]string
		add := func(k, v string) {
			if v != "" {
				pairs = append(pairs, [2]string{k, v})
			}
		}
		add("name", resp.Name)
		add("version", resp.Version)
		add("os", resp.OS)
		add("os-version", resp.OSVersion)
		add("vendor", resp.Vendor)
		add("support-url", resp.SupportURL)
		add("address", resp.Address)
		add("date", resp.Date)
		add("command", resp.Command)
		add("arguments", resp.Arguments)
		add("environment", resp.Environment)
		enc.Special('(')
		for i, kv := range pairs {
			if i > 0 {
				enc.SP()
			}
			enc.Quoted(kv[0]).SP().Quoted(kv[1])
		}
		enc.Special(')')
	}
	return enc.CRLF()
}
