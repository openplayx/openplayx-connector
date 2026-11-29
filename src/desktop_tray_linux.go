package main

func runDesktopTray(store *Store) error {
	err := runSNITray(store)
	if err != nil {
		desktopLinuxNotice(err.Error())
	}
	return err
}
