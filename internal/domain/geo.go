package domain

import "math"

// Coord is a WGS84 latitude/longitude position in degrees.
type Coord struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}

const earthRadiusMeters = 6371000.0

func toRad(deg float64) float64 { return deg * math.Pi / 180.0 }

// Haversine returns the great-circle distance in meters between two points.
func Haversine(a, b Coord) float64 {
	dLat := toRad(b.Lat - a.Lat)
	dLng := toRad(b.Lng - a.Lng)
	lat1 := toRad(a.Lat)
	lat2 := toRad(b.Lat)
	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
	return earthRadiusMeters * c
}

// distanceToSegmentMeters returns the planar distance from p to segment a-b
// using a local equirectangular projection around the segment midpoint. This is
// accurate to well under a meter for the kilometre-scale distances used here.
func distanceToSegmentMeters(p, a, b Coord) float64 {
	mid := Coord{Lat: (a.Lat + b.Lat) / 2, Lng: (a.Lng + b.Lng) / 2}
	latRad := toRad(mid.Lat)
	const metersPerDegLat = 111320.0
	metersPerDegLng := 111320.0 * math.Cos(latRad)
	ax := (a.Lng - mid.Lng) * metersPerDegLng
	ay := (a.Lat - mid.Lat) * metersPerDegLat
	bx := (b.Lng - mid.Lng) * metersPerDegLng
	by := (b.Lat - mid.Lat) * metersPerDegLat
	px := (p.Lng - mid.Lng) * metersPerDegLng
	py := (p.Lat - mid.Lat) * metersPerDegLat
	dx := bx - ax
	dy := by - ay
	if dx == 0 && dy == 0 {
		return math.Sqrt((px-ax)*(px-ax) + (py-ay)*(py-ay))
	}
	t := ((px-ax)*dx + (py-ay)*dy) / (dx*dx + dy*dy)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	cx := ax + t*dx
	cy := ay + t*dy
	return math.Sqrt((px-cx)*(px-cx) + (py-cy)*(py-cy))
}

// MinDistanceToPath returns the shortest distance in meters from p to the
// polyline described by path. An empty path returns +Inf.
func MinDistanceToPath(p Coord, path []Coord) float64 {
	if len(path) == 0 {
		return math.Inf(1)
	}
	if len(path) == 1 {
		return Haversine(p, path[0])
	}
	min := math.Inf(1)
	for i := 0; i+1 < len(path); i++ {
		d := distanceToSegmentMeters(p, path[i], path[i+1])
		if d < min {
			min = d
		}
	}
	return min
}

// NearestVertexIndex returns the index of the path vertex closest to p and the
// distance to it. Used to determine how far along a route a ranger has reached.
func NearestVertexIndex(p Coord, path []Coord) (int, float64) {
	if len(path) == 0 {
		return -1, math.Inf(1)
	}
	idx := 0
	best := Haversine(p, path[0])
	for i := 1; i < len(path); i++ {
		d := Haversine(p, path[i])
		if d < best {
			best = d
			idx = i
		}
	}
	return idx, best
}
