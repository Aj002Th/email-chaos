package identity

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"

	"golang.org/x/crypto/md4"
)

var errInvalidNTLM = errors.New("identity: invalid NTLM message")

type NTLMState struct {
	challenge  [8]byte
	targetInfo []byte
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		// Still compare to avoid timing differences leaking length? ConstantTimeCompare handles lengths.
		return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return b, err
}

func randomToken() (string, error) {
	b, err := randomBytes(32)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s *Service) StartNTLM(type1 []byte) (*NTLMState, []byte, error) {
	if len(type1) < 12 || string(type1[:8]) != "NTLMSSP\x00" || binary.LittleEndian.Uint32(type1[8:12]) != 1 {
		return nil, nil, errInvalidNTLM
	}
	challenge, err := randomBytes(8)
	if err != nil {
		return nil, nil, err
	}
	targetInfo := []byte{0, 0, 0, 0}
	state := &NTLMState{targetInfo: targetInfo}
	copy(state.challenge[:], challenge)
	msg := make([]byte, 48+len(targetInfo))
	copy(msg, "NTLMSSP\x00")
	binary.LittleEndian.PutUint32(msg[8:12], 2)
	// TargetNameFields: len=0 max=0 offset=48
	binary.LittleEndian.PutUint32(msg[16:20], 48)
	binary.LittleEndian.PutUint32(msg[20:24], 0x00088205)
	copy(msg[24:32], challenge)
	binary.LittleEndian.PutUint16(msg[40:42], uint16(len(targetInfo)))
	binary.LittleEndian.PutUint16(msg[42:44], uint16(len(targetInfo)))
	binary.LittleEndian.PutUint32(msg[44:48], 48)
	copy(msg[48:], targetInfo)
	return state, msg, nil
}

func (s *Service) FinishNTLM(state *NTLMState, type3 []byte) (Identity, error) {
	if state == nil || len(type3) < 64 || string(type3[:8]) != "NTLMSSP\x00" || binary.LittleEndian.Uint32(type3[8:12]) != 3 {
		return Identity{}, errInvalidNTLM
	}
	ntResp, err := readSecBuffer(type3, 20)
	if err != nil {
		return Identity{}, err
	}
	domain, err := readUTF16Buffer(type3, 28)
	if err != nil {
		return Identity{}, err
	}
	user, err := readUTF16Buffer(type3, 36)
	if err != nil {
		return Identity{}, err
	}
	user = strings.TrimSpace(user)
	if user == "" {
		return Identity{}, errInvalidNTLM
	}
	if len(ntResp) <= 16 || ntResp[16] != 1 || ntResp[17] != 1 {
		return Identity{}, ErrInvalidCredentials
	}
	if password := s.cfg.Current().Auth.Password; password != "" {
		h := md4.New()
		h.Write(encodeUTF16LE(password))
		ntHash := h.Sum(nil)
		mac := hmac.New(md5.New, ntHash)
		mac.Write(state.challenge[:])
		mac.Write(ntResp[16:])
		expected := mac.Sum(nil)
		if subtle.ConstantTimeCompare(expected, ntResp[:16]) != 1 {
			return Identity{}, ErrInvalidCredentials
		}
	}
	email := strings.ToLower(user)
	if !strings.Contains(email, "@") {
		if domain != "" {
			email = strings.ToLower(user + "@" + domain)
		} else {
			email = strings.ToLower(user + "@localhost")
		}
	}
	return Identity{Email: NormalizeEmail(email)}, nil
}

func readSecBuffer(msg []byte, field int) ([]byte, error) {
	if field+8 > len(msg) {
		return nil, errInvalidNTLM
	}
	length := int(binary.LittleEndian.Uint16(msg[field : field+2]))
	offset := int(binary.LittleEndian.Uint32(msg[field+4 : field+8]))
	if length < 0 || offset < 0 || offset+length > len(msg) {
		return nil, errInvalidNTLM
	}
	return msg[offset : offset+length], nil
}

func readUTF16Buffer(msg []byte, field int) (string, error) {
	raw, err := readSecBuffer(msg, field)
	if err != nil {
		return "", err
	}
	if len(raw)%2 != 0 {
		return "", errInvalidNTLM
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	return string(utf16.Decode(u)), nil
}

func encodeUTF16LE(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(out[i*2:], v)
	}
	return out
}
