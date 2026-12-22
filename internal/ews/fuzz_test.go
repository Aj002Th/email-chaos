package ews

import "testing"

func FuzzEWSSOAPAction(f *testing.F) {
	f.Add([]byte(`<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><m:GetFolder xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages"/></s:Body></s:Envelope>`))
	f.Add([]byte(`<Envelope><Body><GetItem><ItemIds/></GetItem></Body></Envelope>`))
	f.Add([]byte(`<bad`))
	f.Fuzz(func(t *testing.T, data []byte) {
		root, err := parseXML(data)
		if err != nil || root == nil {
			return
		}
		if body := root.child("Body"); body != nil {
			for _, child := range body.Children {
				_ = child.Name
				_ = child.find("ItemId")
				_ = child.findAll("FolderId")
			}
		}
	})
}
