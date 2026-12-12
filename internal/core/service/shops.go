package service

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/mustafaGlobal/pik-mcp/internal/core/domain"
	"github.com/mustafaGlobal/pik-mcp/internal/core/port"
)

// ResolveShopCity turns a city ID or name into a city ID and display name
// for shop search. Names match whole normalised names only; a name shared by
// several cities is an error that lists them. A numeric ID is accepted as
// given, with its name filled in when the city list can be loaded.
func ResolveShopCity(ctx context.Context, gateway port.PikGateway, value string) (int, string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, "", nil
	}
	if id, err := strconv.Atoi(value); err == nil {
		if id <= 0 {
			return 0, "", fmt.Errorf("invalid city id %d: must be positive", id)
		}
		_, byID, lerr := LoadCityHierarchy(ctx, gateway)
		if lerr == nil {
			if info, ok := byID[id]; ok {
				return id, info.City.Name, nil
			}
		}
		return id, "", nil
	}
	_, byID, err := LoadCityHierarchy(ctx, gateway)
	if err != nil {
		return 0, "", fmt.Errorf("loading cities: %w", err)
	}
	want := domain.NormaliseText(value)
	var matches []CityInfo
	for _, info := range byID {
		if domain.NormaliseText(info.City.Name) == want {
			matches = append(matches, info)
		}
	}
	switch len(matches) {
	case 0:
		return 0, "", fmt.Errorf("unknown city %q", value)
	case 1:
		return matches[0].City.ID, matches[0].City.Name, nil
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].City.ID < matches[j].City.ID })
	labels := make([]string, 0, len(matches))
	for _, m := range matches {
		labels = append(labels, fmt.Sprintf("%s (%d, %s)", m.City.Name, m.City.ID, m.CantonName))
	}
	return 0, "", fmt.Errorf("city %q is ambiguous: %s; pass the city id", value, strings.Join(labels, "; "))
}

// SearchShops resolves the city filter, runs the shop search and labels the
// result with the city name.
func SearchShops(ctx context.Context, gateway port.PikGateway, query, city string, page int) (domain.ShopsPage, error) {
	sg, ok := port.AsShopsGateway(gateway)
	if !ok {
		return domain.ShopsPage{}, fmt.Errorf("gateway does not support shop search")
	}
	q, err := domain.NormalizeShopSearch(domain.ShopSearchQuery{Query: query, Page: page})
	if err != nil {
		return domain.ShopsPage{}, err
	}
	if strings.TrimSpace(city) != "" && q.Query == "" {
		return domain.ShopsPage{}, fmt.Errorf("a city filter needs a shop name query: PIK's shop search requires a name")
	}
	cityID, cityName, err := ResolveShopCity(ctx, gateway, city)
	if err != nil {
		return domain.ShopsPage{}, err
	}
	q.CityID = cityID
	res, err := sg.SearchShops(ctx, q)
	if err != nil {
		return domain.ShopsPage{}, err
	}
	if cityName != "" {
		res.City = cityName
		for i := range res.Shops {
			res.Shops[i].City = cityName
		}
	}
	return res, nil
}
