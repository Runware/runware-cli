package put

import "golang.org/x/sys/windows"

func interfaceTX(device uploadInterface) (uint64, bool) {
	row := windows.MibIfRow2{InterfaceIndex: uint32(device.index)}
	err := windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row)
	return row.OutOctets, err == nil && windows.UTF16ToString(row.Alias[:]) == device.name
}
