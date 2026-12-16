package middleware

import "encoding/binary"

func encodeStoredResponse(status int, contentType string, body []byte) []byte {
	ct := []byte(contentType)
	if len(ct) > 65535 {
		ct = ct[:65535]
	}
	buf := make([]byte, 6+len(ct)+len(body))
	binary.BigEndian.PutUint32(buf[0:4], uint32(status))
	binary.BigEndian.PutUint16(buf[4:6], uint16(len(ct)))
	copy(buf[6:6+len(ct)], ct)
	copy(buf[6+len(ct):], body)
	return buf
}

func decodeStoredResponse(data []byte) (status int, contentType string, body []byte, ok bool) {
	if len(data) < 6 {
		return 0, "", nil, false
	}
	status = int(binary.BigEndian.Uint32(data[0:4]))
	ctLen := int(binary.BigEndian.Uint16(data[4:6]))
	if len(data) < 6+ctLen {
		return 0, "", nil, false
	}
	contentType = string(data[6 : 6+ctLen])
	body = data[6+ctLen:]
	return status, contentType, body, true
}
