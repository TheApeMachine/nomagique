package cluster

import (
	"fmt"
	"math"

	"github.com/theapemachine/nomagique/physics/sensorium"
)

/*
NodeSlot identifies one compute device on a worker node along with its
scheduling weight.
*/
type NodeSlot struct {
	Endpoint string
	Device   sensorium.Device
	Weight   float64
}

/*
SlabAssignment records the X-slab range and transposed Poisson Y-Z pencil range
assigned to a single rank.
*/
type SlabAssignment struct {
	Rank     int
	Endpoint string
	DeviceID int
	Weight   float64
	XBegin   int
	XEnd     int
	YZBegin  int
	YZEnd    int
	Halo     int
}

/*
SlabPlan holds the full domain decomposition across all active ranks.
*/
type SlabPlan struct {
	GlobalX int
	GlobalY int
	GlobalZ int
	Slabs   []SlabAssignment
}

/*
Partitioner splits a 3D periodic grid into weighted contiguous X-slabs and
transposed Poisson Y-Z pencil slices across heterogeneous GPUs.
*/
type Partitioner struct{}

/*
Build produces a non-overlapping SlabPlan covering [0, gx) along X and
[0, gy*gz) along transposed Y-Z pencils.
*/
func (p Partitioner) Build(gx, gy, gz int, slots []NodeSlot) (SlabPlan, error) {
	if gx <= 0 || gy <= 0 || gz <= 0 {
		return SlabPlan{}, fmt.Errorf("cluster: invalid global grid %dx%dx%d", gx, gy, gz)
	}
	ranks := len(slots)
	if ranks == 0 {
		return SlabPlan{}, fmt.Errorf("cluster: at least one compute slot required")
	}
	minWidth := 1
	if ranks > 1 {
		if gx >= 2*ranks {
			minWidth = 2
		} else if gx < ranks {
			return SlabPlan{}, fmt.Errorf("cluster: globalX=%d smaller than rank count=%d", gx, ranks)
		}
	}

	weights := make([]float64, ranks)
	sumW := 0.0
	for i, slot := range slots {
		w := slot.Weight
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			w = slot.Device.Weight
		}
		if w <= 0 || math.IsNaN(w) || math.IsInf(w, 0) {
			w = 1
		}
		weights[i] = w
		sumW += w
	}

	xWidths := p.splitInteger(gx, minWidth, weights, sumW)
	yzTotal := gy * gz
	yzCounts := p.splitInteger(yzTotal, 0, weights, sumW)

	halo := 0
	if ranks > 1 {
		halo = 2
	}

	slabs := make([]SlabAssignment, ranks)
	xCur := 0
	yzCur := 0
	for r := range ranks {
		slabs[r] = SlabAssignment{
			Rank:     r,
			Endpoint: slots[r].Endpoint,
			DeviceID: slots[r].Device.ID,
			Weight:   weights[r],
			XBegin:   xCur,
			XEnd:     xCur + xWidths[r],
			YZBegin:  yzCur,
			YZEnd:    yzCur + yzCounts[r],
			Halo:     halo,
		}
		xCur += xWidths[r]
		yzCur += yzCounts[r]
	}

	return SlabPlan{
		GlobalX: gx,
		GlobalY: gy,
		GlobalZ: gz,
		Slabs:   slabs,
	}, nil
}

func (p Partitioner) splitInteger(total, minimum int, weights []float64, sumW float64) []int {
	n := len(weights)
	out := make([]int, n)
	for i := range n {
		out[i] = minimum
	}
	rem := total - n*minimum
	if rem <= 0 {
		return out
	}

	fracs := make([]float64, n)
	assigned := 0
	for i, w := range weights {
		exact := float64(rem) * (w / sumW)
		whole := int(math.Floor(exact))
		out[i] += whole
		fracs[i] = exact - float64(whole)
		assigned += whole
	}
	leftover := rem - assigned
	for leftover > 0 {
		best := 0
		for i := 1; i < n; i++ {
			if fracs[i] > fracs[best] {
				best = i
			}
		}
		out[best]++
		fracs[best] = -1
		leftover--
	}
	return out
}

/*
OwnerOf maps a global X position into the rank owning that discrete grid cell.
*/
func (p Partitioner) OwnerOf(plan SlabPlan, xPos float32, dx float64) int {
	if len(plan.Slabs) <= 1 || !(dx > 0) {
		return 0
	}
	lx := float64(plan.GlobalX) * dx
	wrapped := math.Mod(float64(xPos), lx)
	if wrapped < 0 {
		wrapped += lx
	}
	if wrapped >= lx {
		wrapped = 0
	}
	cellX := int(math.Floor(wrapped/dx)) % plan.GlobalX
	for _, s := range plan.Slabs {
		if cellX >= s.XBegin && cellX < s.XEnd {
			return s.Rank
		}
	}
	return 0
}

/*
SlabConfig converts a SlabAssignment into a sensorium.SlabConfig.
*/
func (p Partitioner) SlabConfig(plan SlabPlan, rank int) sensorium.SlabConfig {
	s := plan.Slabs[rank]
	return sensorium.SlabConfig{
		DeviceID: s.DeviceID,
		Rank:     s.Rank,
		Ranks:    len(plan.Slabs),
		GlobalX:  plan.GlobalX,
		GlobalY:  plan.GlobalY,
		GlobalZ:  plan.GlobalZ,
		XBegin:   s.XBegin,
		XEnd:     s.XEnd,
		YZBegin:  s.YZBegin,
		YZEnd:    s.YZEnd,
		Halo:     s.Halo,
	}
}
