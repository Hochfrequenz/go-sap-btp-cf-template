package main

// demoRoutes are the routes demos.go mounts, added to Test_RouterAllowList's
// allow-list. apply-config replaces this file together with demos.go: a
// fork's own routes go into its allow-list in router_test.go or here.
var demoRoutes = map[string]bool{
	"GET /api/adt-discovery": true,
	"POST /api/adt-checkrun": true,
}
