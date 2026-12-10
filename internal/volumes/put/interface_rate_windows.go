package put

import "golang.org/x/sys/windows"

func interfaceTX(device uploadInterface) (uint64, bool) {
	return windowsInterfaceTX(device, windows.GetIfEntry2Ex)
}

func windowsInterfaceTX(device uploadInterface, get func(uint32, *windows.MibIfRow2) error) (uint64, bool) {
	row := windows.MibIfRow2{InterfaceIndex: uint32(device.index)}
	if err := get(windows.MibIfEntryNormal, &row); err != nil || windows.UTF16ToString(row.Alias[:]) != device.name {
		return 0, false
	}
	return row.OutOctets, true
}
